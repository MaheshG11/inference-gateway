// Package chatdb stores chat sessions and their messages in ScyllaDB.
package chatdb

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gocql/gocql"

	"inference-gateway/internal/token"
)

var (
	ErrNotFound = errors.New("chat session not found")
	ErrTooLarge = errors.New("message is too large")
	ErrBusy     = errors.New("too many messages are being added to this chat session")
)

const (
	// MaxContent is the most bytes a message may have. Scylla is made for small
	// values; larger things such as images belong elsewhere, with a link in here.
	MaxContent = 1 << 20

	maxAddAttempts = 10
)

//go:embed schema.cql
var schema string

// Session is a chat session as its user sees it in a list.
type Session struct {
	ID        string
	CreatedAt time.Time
}

// Status tells whether a message is whole.
type Status string

const (
	Complete Status = "complete"
	CutOff   Status = "cut_off" // the answer broke off, or the user stopped it
)

type Message struct {
	Seq       int // set by AddMessage
	Role      string
	Content   string // JSON, as in the request
	Model     string // empty unless a model wrote it
	Status    Status
	CreatedAt time.Time // set by AddMessage
}

// Store is safe for concurrent use.
type Store struct {
	db *gocql.Session
}

func New(db *gocql.Session) *Store { return &Store{db: db} }

// Migrate creates the tables that are missing. It does not change existing ones.
func (s *Store) Migrate(ctx context.Context) error {
	for stmt := range strings.SplitSeq(schema, ";") { // Scylla takes one at a time
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if err := s.db.Query(stmt).WithContext(ctx).Exec(); err != nil {
			return fmt.Errorf("create chat tables: %w", err)
		}
	}
	return nil
}

// CreateSession starts a chat session for the user and returns its new ID.
func (s *Store) CreateSession(ctx context.Context, userID string) (string, error) {
	id, now := token.New(), timestamp()
	// A logged batch: if one of the rows is written, the other will be too.
	b := s.db.Batch(gocql.LoggedBatch).WithContext(ctx)
	b.Query("INSERT INTO chat_sessions (session_id, user_id, created_at) VALUES (?, ?, ?)", id, userID, now)
	b.Query("INSERT INTO sessions_by_user (user_id, created_at, session_id) VALUES (?, ?, ?)", userID, now, id)
	for i := range b.Entries {
		b.Entries[i].Idempotent = true // see read: a second time writes the same rows
	}
	if err := b.Exec(); err != nil {
		return "", fmt.Errorf("create chat session: %w", err)
	}
	return id, nil
}

// Owner returns the ID of the user that the chat session belongs to, or ErrNotFound.
func (s *Store) Owner(ctx context.Context, sessionID string) (userID string, err error) {
	err = s.read(ctx, "SELECT user_id FROM chat_sessions WHERE session_id = ?", sessionID).Scan(&userID)
	if errors.Is(err, gocql.ErrNotFound) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("chat session owner: %w", err)
	}
	return userID, nil
}

// Sessions returns the user's latest chat sessions, at most limit, newest first.
func (s *Store) Sessions(ctx context.Context, userID string, limit int) ([]Session, error) {
	iter := s.read(ctx, "SELECT session_id, created_at FROM sessions_by_user WHERE user_id = ? LIMIT ?", userID, limit).Iter()
	var all []Session
	var one Session
	for iter.Scan(&one.ID, &one.CreatedAt) {
		all = append(all, one)
	}
	if err := iter.Close(); err != nil {
		return nil, fmt.Errorf("list chat sessions: %w", err)
	}
	return all, nil
}

// AddMessage saves m as the last message of the chat session and returns its
// number. It does not check that the session exists. After an error such as a
// timeout the message may have been saved all the same.
func (s *Store) AddMessage(ctx context.Context, sessionID string, m Message) (seq int, err error) {
	if len(m.Content) > MaxContent {
		return 0, ErrTooLarge
	}
	err = s.read(ctx, "SELECT seq FROM messages WHERE session_id = ? LIMIT 1", sessionID).Scan(&seq)
	if err != nil && !errors.Is(err, gocql.ErrNotFound) {
		return 0, fmt.Errorf("last message: %w", err)
	}
	for range maxAddAttempts {
		seq++
		// IF NOT EXISTS makes the nodes agree on who gets the number when two
		// requests want it. A plain insert would overwrite the other message.
		added, err := s.db.Query(`INSERT INTO messages (session_id, seq, role, content, model, status, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?) IF NOT EXISTS`,
			sessionID, seq, m.Role, m.Content, m.Model, string(m.Status), timestamp()).
			WithContext(ctx).MapScanCAS(map[string]any{})
		if err != nil {
			return 0, fmt.Errorf("add message: %w", err)
		}
		if added {
			return seq, nil
		}
	}
	return 0, ErrBusy
}

// Messages returns the latest messages of the chat session, at most limit, in the
// order in which they were said.
func (s *Store) Messages(ctx context.Context, sessionID string, limit int) ([]Message, error) {
	iter := s.read(ctx, `SELECT seq, role, content, model, status, created_at
		FROM messages WHERE session_id = ? LIMIT ?`, sessionID, limit).Iter()
	var all []Message
	var one Message
	for iter.Scan(&one.Seq, &one.Role, &one.Content, &one.Model, &one.Status, &one.CreatedAt) {
		all = append(all, one)
	}
	if err := iter.Close(); err != nil {
		return nil, fmt.Errorf("load messages: %w", err)
	}
	slices.Reverse(all) // the table has the newest first
	return all, nil
}

// read prepares a query that changes nothing. Idempotent lets the driver send it to
// another node if the first one fails. That is not allowed for AddMessage: the message
// could have been saved already, and would then be there twice.
func (s *Store) read(ctx context.Context, cql string, args ...any) *gocql.Query {
	return s.db.Query(cql, args...).WithContext(ctx).Idempotent(true)
}

// timestamp is the current time as precise as Scylla stores it.
func timestamp() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }
