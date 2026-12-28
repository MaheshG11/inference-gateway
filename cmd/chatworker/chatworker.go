package main

import (
	"encoding/json"
	"net/http"

	"inference-gateway/internal/common"
	"inference-gateway/internal/config"
)

const maxBody = 32 << 20 // the gateway's default limit

// worker will hold what the handlers share, such as the connection to the model.
type worker struct{}

// newHandler returns the chat node's routes. It trusts its caller: the gateway has
// already checked that the user may use the session.
func newHandler() http.Handler {
	wk := &worker{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", wk.completions)
	mux.HandleFunc("POST /v1/chat/sessions", wk.createSession)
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
func (wk *worker) createSession(w http.ResponseWriter, _ *http.Request) {
	// TODO: store a new random session ID for the user that the gateway names.
	common.NotImplemented(w, "creating a chat session")
}

func badRequest(w http.ResponseWriter, msg string) {
	common.WriteError(w, config.OpenAI, http.StatusBadRequest, "invalid_request_error", msg)
}
