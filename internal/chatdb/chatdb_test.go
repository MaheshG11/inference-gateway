package chatdb

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gocql/gocql"

	"inference-gateway/internal/scylla"
)

const ann, bob = "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"

// store is shared by the tests, because creating tables is slow. It is nil without
// a database.
var store *Store

// TestMain runs the tests in a keyspace of their own, so they never touch other data
// in the database, and removes it afterwards.
func TestMain(m *testing.M) {
	hosts := os.Getenv("TEST_SCYLLA_HOSTS")
	if hosts == "" {
		os.Exit(m.Run())
	}
	code, err := withKeyspace(strings.Split(hosts, ","), m.Run)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(code)
}

func withKeyspace(hosts []string, run func() int) (code int, err error) {
	ctx, name := context.Background(), "test_"+strings.ToLower(rand.Text())
	if err := scylla.CreateKeyspace(ctx, hosts, name, 3); err != nil {
		return 0, err
	}
	db, err := scylla.Connect(hosts, name)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	defer func() { err = errors.Join(err, db.Query("DROP KEYSPACE "+name).Exec()) }()
	store = New(db)
	// The chat workers may all start at the same time.
	errs := make([]error, 3)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = store.Migrate(ctx) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return 0, err
	}
	return run(), nil
}

func newSession(t *testing.T, user string) string {
	t.Helper()
	if store == nil {
		t.Skip("TEST_SCYLLA_HOSTS is not set")
	}
	id, err := store.CreateSession(t.Context(), user)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func add(t *testing.T, session, content string) int {
	t.Helper()
	seq, err := store.AddMessage(t.Context(), session, Message{Role: "user", Content: content, Status: Complete})
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

func TestOwner(t *testing.T) {
	hers, his := newSession(t, ann), newSession(t, bob)
	for id, want := range map[string]string{hers: ann, his: bob} {
		if got, err := store.Owner(t.Context(), id); got != want || err != nil {
			t.Errorf("got %q, %v; want %q", got, err, want)
		}
	}
	if got, err := store.Owner(t.Context(), "nope"); got != "" || !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown session: got %q, %v", got, err)
	}
	if _, err := store.CreateSession(t.Context(), "not an ID"); err == nil {
		t.Error("no error for a user ID that is not one")
	}
}

func TestSessionsNewestFirst(t *testing.T) {
	// New users, so that sessions of an earlier round do not count.
	carol, dave := gocql.MustRandomUUID().String(), gocql.MustRandomUUID().String()
	var ids []string
	for range 4 {
		ids = append(ids, newSession(t, carol))
		time.Sleep(2 * time.Millisecond) // the time is stored in milliseconds
	}
	slices.Reverse(ids)
	for limit, want := range map[int][]string{10: ids, 2: ids[:2]} {
		got, err := store.Sessions(t.Context(), carol, limit)
		if err != nil {
			t.Fatal(err)
		}
		var gotIDs []string
		for _, s := range got {
			gotIDs = append(gotIDs, s.ID)
			if d := time.Since(s.CreatedAt); d < 0 || d > time.Minute {
				t.Errorf("created %v ago", d)
			}
		}
		if !slices.Equal(gotIDs, want) {
			t.Errorf("limit %d: got %v, want %v", limit, gotIDs, want)
		}
	}
	if got, err := store.Sessions(t.Context(), dave, 10); len(got) != 0 || err != nil {
		t.Errorf("user without sessions: got %v, %v", got, err)
	}
}

func TestMessagesInOrder(t *testing.T) {
	id, other := newSession(t, ann), newSession(t, ann)
	add(t, other, `"other"`)
	for i := range 12 { // more than 9, so that sorting as text would be wrong
		if seq := add(t, id, fmt.Sprintf(`"%d"`, i+1)); seq != i+1 {
			t.Errorf("message %d got number %d", i+1, seq)
		}
	}
	for limit, first := range map[int]int{100: 1, 5: 8} {
		got, err := store.Messages(t.Context(), id, limit)
		if err != nil || len(got) != 13-first {
			t.Fatalf("limit %d: got %d messages, %v", limit, len(got), err)
		}
		for i, m := range got {
			if want := first + i; m.Seq != want || m.Content != fmt.Sprintf(`"%d"`, want) {
				t.Errorf("limit %d: position %d has %d %s, want %d", limit, i, m.Seq, m.Content, want)
			}
		}
	}
	if got, err := store.Messages(t.Context(), "nope", 5); len(got) != 0 || err != nil {
		t.Errorf("unknown session: got %v, %v", got, err)
	}
}

func TestMessageIsKeptAsItIs(t *testing.T) {
	id := newSession(t, ann)
	want := Message{Role: "assistant", Content: `[{"type":"text","text":"héllo 👋 '; --"}]`, Model: "m-1", Status: CutOff}
	if _, err := store.AddMessage(t.Context(), id, want); err != nil {
		t.Fatal(err)
	}
	got, err := store.Messages(t.Context(), id, 1)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v, %v", got, err)
	}
	if d := time.Since(got[0].CreatedAt); d < 0 || d > time.Minute {
		t.Errorf("created %v ago", d)
	}
	want.Seq, want.CreatedAt = 1, got[0].CreatedAt
	if got[0] != want {
		t.Errorf("got %+v, want %+v", got[0], want)
	}
}

func TestMessageSize(t *testing.T) {
	id := newSession(t, ann)
	big := strings.Repeat("x", MaxContent)
	add(t, id, big)
	if _, err := store.AddMessage(t.Context(), id, Message{Content: big + "x"}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("got %v, want ErrTooLarge", err)
	}
	if got, err := store.Messages(t.Context(), id, 10); err != nil || len(got) != 1 || got[0].Content != big {
		t.Errorf("got %d messages, %v", len(got), err)
	}
}

// No message may be lost or overwritten, and no number left out.
func TestMessagesAtTheSameTime(t *testing.T) {
	id := newSession(t, ann)
	const n = 6
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if _, err := store.AddMessage(t.Context(), id, Message{Content: fmt.Sprint(i)}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	got, err := store.Messages(t.Context(), id, 100)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i, m := range got {
		seen[m.Content] = true
		if m.Seq != i+1 {
			t.Errorf("position %d has number %d", i, m.Seq)
		}
	}
	if len(got) != n || len(seen) != n {
		t.Errorf("got %d messages, %d different; want %d", len(got), len(seen), n)
	}
}

func TestStopsWithContext(t *testing.T) {
	id := newSession(t, ann)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := store.AddMessage(ctx, id, Message{Content: "x"}); !errors.Is(err, context.Canceled) {
		t.Errorf("AddMessage: got %v", err)
	}
	if _, err := store.CreateSession(ctx, ann); !errors.Is(err, context.Canceled) {
		t.Errorf("CreateSession: got %v", err)
	}
}
