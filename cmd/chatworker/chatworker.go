package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"inference-gateway/internal/chatdb"
	"inference-gateway/internal/common"
	"inference-gateway/internal/config"
	"inference-gateway/internal/session"
	upstream "inference-gateway/internal/worker"
)

const maxBody = 32 << 20 // the gateway's default limit

// chatStore is what the handlers need from chatdb.Store. Tests use a fake one.
type chatStore interface {
	CreateSession(ctx context.Context, userID string) (sessionID string, err error)
	Owner(ctx context.Context, sessionID string) (userID string, err error)
	Messages(ctx context.Context, sessionID string, limit int) ([]chatdb.Message, error)
	AddMessage(ctx context.Context, sessionID string, m chatdb.Message) (seq int, err error)
}

// worker holds what the handlers share.
type worker struct {
	chats      chatStore
	router     *upstream.Worker // passes requests on to the model servers
	maxHistory int              // how many stored messages the model gets
}

// newHandler returns the chat node's routes. It trusts its caller, the
// gateway, to name the logged-in user in session.UserHeader and to have checked that
// the chat session is theirs.
func newHandler(wk *worker) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", wk.completions)
	mux.HandleFunc("POST /v1/chat/sessions", wk.createSession)
	mux.HandleFunc("GET /v1/chat/sessions/{id}", wk.sessionOwner)
	return mux
}

type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"` // a string or a list of parts
}

// completions sends the user's new message, after the stored ones of the chat
// session, to the model and passes the answer on as it arrives. Both are stored if the
// model answers.
func (wk *worker) completions(w http.ResponseWriter, r *http.Request) {
	if _, ok := userID(w, r); !ok {
		return
	}
	sessionID := r.URL.Query().Get("session_id")
	if sessionID == "" {
		badRequest(w, "session_id is required")
		return
	}
	// A map keeps the fields that only the model knows, such as temperature.
	var req map[string]json.RawMessage
	if !common.ReadJSON(w, r, maxBody, &req) {
		return
	}
	question, ok := newMessage(req["messages"])
	if !ok {
		badRequest(w, "messages must hold only the user's new message; the earlier ones are stored")
		return
	}
	if len(question.Content) > chatdb.MaxContent {
		common.WriteError(w, config.OpenAI, http.StatusRequestEntityTooLarge, "invalid_request_error", chatdb.ErrTooLarge.Error())
		return
	}
	history, err := wk.chats.Messages(r.Context(), sessionID, wk.maxHistory)
	if err != nil {
		failed(w, r, "loading the chat history", err)
		return
	}
	resp, err := wk.askModel(r.Context(), req, history, question)
	if err != nil {
		failed(w, r, "asking the model", err)
		return
	}
	if resp.StatusCode == http.StatusOK {
		if err := wk.store(r.Context(), sessionID, question, resp); err != nil {
			resp.Body.Close()
			failed(w, r, "saving the chat", err)
			return
		}
	}
	if err := common.Relay(w, resp); err != nil && r.Context().Err() == nil {
		slog.Error("the model's answer broke off", "error", err)
		// The status is already sent; drop the connection so the gateway sees a
		// broken answer rather than a complete-looking one.
		panic(http.ErrAbortHandler)
	}
}

// newMessage returns the only message in messages, which must be the user's. A client
// that sends the whole conversation is refused, or the model would see it twice.
func newMessage(messages json.RawMessage) (message, bool) {
	var all []message
	if json.Unmarshal(messages, &all) != nil || len(all) != 1 {
		return message{}, false
	}
	m := all[0]
	return m, m.Role == "user" && len(m.Content) > 0 && string(m.Content) != "null"
}

// askModel sends req, with history and question as its messages, to the router, which
// has a model answer it. The caller must close the answer's body.
func (wk *worker) askModel(ctx context.Context, req map[string]json.RawMessage, history []chatdb.Message, question message) (*http.Response, error) {
	var messages []message
	for i := 1; i < len(history); i++ {
		// Only questions with their answers: many models refuse a chat in which user
		// and assistant do not take turns. A question has no answer if the model failed,
		// and an answer has no question if that is just beyond the limit.
		q, a := history[i-1], history[i]
		if q.Role == "user" && a.Role == "assistant" {
			messages = append(messages,
				message{Role: q.Role, Content: json.RawMessage(q.Content)},
				message{Role: a.Role, Content: json.RawMessage(a.Content)})
		}
	}
	all, err := json.Marshal(append(messages, question))
	if err != nil {
		return nil, err
	}
	req["messages"] = all
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	// The model gets a new request, without the session ID and the user.
	out, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	out.Header.Set("Content-Type", "application/json")
	return wk.router.Process(out)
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
