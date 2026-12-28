package main

import (
	"encoding/json"
	"net/http"

	"inference-gateway/internal/common"
	"inference-gateway/internal/config"
	"inference-gateway/internal/session"
)

const maxBody = 32 << 20 // the gateway's default limit

// worker will hold what the handlers share, such as the connection to the model.
type worker struct{}

// newHandler returns the chat node's routes. It trusts its caller, the
// gateway, to name the logged-in user in session.UserHeader and to have checked that
// the chat session is theirs.
func newHandler() http.Handler {
	wk := &worker{}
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

// createSession starts a chat session for the user and returns its ID.
func (wk *worker) createSession(w http.ResponseWriter, r *http.Request) {
	if _, ok := userID(w, r); !ok {
		return
	}
	// TODO: store a new random session ID for this user.
	common.NotImplemented(w, "creating a chat session")
}

// sessionOwner tells the gateway whose chat session this is: 200 with
// {"user_id": "..."}, or 404. Only the gateway asks this, not clients.
func (wk *worker) sessionOwner(w http.ResponseWriter, _ *http.Request) {
	// TODO: look up the owner. Until then this must not answer 200.
	common.NotImplemented(w, "looking up a chat session")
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

func badRequest(w http.ResponseWriter, msg string) {
	common.WriteError(w, config.OpenAI, http.StatusBadRequest, "invalid_request_error", msg)
}
