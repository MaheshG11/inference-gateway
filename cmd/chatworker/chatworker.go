package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"inference-gateway/internal/chatdb"
	"inference-gateway/internal/common"
	"inference-gateway/internal/config"
	"inference-gateway/internal/session"
)

const maxBody = 32 << 20 // the gateway's default limit

// chatStore is what the handlers need from chatdb.Store. Tests use a fake one.
type chatStore interface {
	CreateSession(ctx context.Context, userID string) (sessionID string, err error)
	Owner(ctx context.Context, sessionID string) (userID string, err error)
}

// worker holds what the handlers share.
type worker struct {
	chats chatStore
}

// newHandler returns the chat node's routes. It trusts its caller, the
// gateway, to name the logged-in user in session.UserHeader and to have checked that
// the chat session is theirs.
func newHandler(chats chatStore) http.Handler {
	wk := &worker{chats: chats}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", wk.completions)
	mux.HandleFunc("POST /v1/chat/sessions", wk.createSession)
	mux.HandleFunc("GET /v1/chat/sessions/{id}", wk.sessionOwner)
	return mux
}

// request holds the fields this node uses; clients may send more.
type request struct {
	Model    string    `json:"model"`
	Messages []message `json:"messages"`
	Stream   bool      `json:"stream"`
}

type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"` // a string or a list of parts
}

// completions answers the last message of a conversation.
func (wk *worker) completions(w http.ResponseWriter, r *http.Request) {
	if _, ok := userID(w, r); !ok {
		return
	}
	if r.URL.Query().Get("session_id") == "" {
		badRequest(w, "session_id is required")
		return
	}
	var req request
	if !common.ReadJSON(w, r, maxBody, &req) {
		return
	}
	if len(req.Messages) == 0 {
		badRequest(w, "messages must not be empty")
		return
	}
	// TODO: ask the model. With req.Stream, send the answer as server-sent
	// events while it is generated; otherwise as one JSON object.
	common.NotImplemented(w, "chat")
}

// createSession starts a chat session for the user and answers 201 with
// {"session_id": "..."}.
func (wk *worker) createSession(w http.ResponseWriter, r *http.Request) {
	user, ok := userID(w, r)
	if !ok {
		return
	}
	id, err := wk.chats.CreateSession(r.Context(), user)
	if err != nil {
		failed(w, r, "creating a chat session", err)
		return
	}
	common.WriteJSON(w, http.StatusCreated, map[string]string{"session_id": id})
}

// sessionOwner tells the gateway whose chat session this is: 200 with a
// session.Answer, or 404. Only the gateway asks this, not clients.
func (wk *worker) sessionOwner(w http.ResponseWriter, r *http.Request) {
	owner, err := wk.chats.Owner(r.Context(), r.PathValue("id"))
	if errors.Is(err, chatdb.ErrNotFound) {
		common.WriteError(w, config.OpenAI, http.StatusNotFound, "not_found_error", err.Error())
		return
	}
	if err != nil {
		failed(w, r, "looking up a chat session", err)
		return
	}
	common.WriteJSON(w, http.StatusOK, session.Answer{UserID: owner})
}

// userID returns the user that the gateway named. If there is none it answers the
// request itself and returns false.
func userID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.Header.Get(session.UserHeader)
	if id == "" {
		common.WriteError(w, config.OpenAI, http.StatusUnauthorized, "authentication_error", "the gateway did not name a user")
		return "", false
	}
	return id, true
}

// failed answers a request that broke off through no fault of the client. The
// reason goes to the log only.
func failed(w http.ResponseWriter, r *http.Request, what string, err error) {
	if r.Context().Err() != nil { // the gateway stopped waiting
		return
	}
	slog.Error(what+" failed", "error", err)
	common.WriteError(w, config.OpenAI, http.StatusInternalServerError, "api_error", what+" failed")
}

func badRequest(w http.ResponseWriter, msg string) {
	common.WriteError(w, config.OpenAI, http.StatusBadRequest, "invalid_request_error", msg)
}
