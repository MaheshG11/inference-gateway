package main

import (
	"net/http"

	"inference-gateway/internal/common"
	"inference-gateway/internal/config"
	"inference-gateway/internal/session"
)

const maxBody = 64 << 10

// worker will hold what the handlers share, such as the user storage.
type worker struct{}

// newHandler returns the auth node's routes. The gateway passes the POST routes on
// from clients, and calls verify itself.
func newHandler() http.Handler {
	wk := &worker{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/auth/signup", wk.signup)
	mux.HandleFunc("POST /v1/auth/login", wk.login)
	mux.HandleFunc("POST /v1/auth/sessions", wk.createSession)
	mux.HandleFunc("GET /v1/auth/verify", wk.verify)
	return mux
}

type credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// signup creates a user.
func (wk *worker) signup(w http.ResponseWriter, r *http.Request) {
	if _, ok := readCredentials(w, r); !ok {
		return
	}
	// TODO: store the user with a slow password hash; refuse a used email.
	common.NotImplemented(w, "sign-up")
}

// login checks the password and sets the user_token cookie.
func (wk *worker) login(w http.ResponseWriter, r *http.Request) {
	if _, ok := readCredentials(w, r); !ok {
		return
	}
	// TODO: check the password, limit guessing, and set a random token as a
	// cookie with HttpOnly, Secure, SameSite=Lax and Path=/.
	common.NotImplemented(w, "login")
}

// createSession starts a chat session for the logged-in user and returns its ID.
func (wk *worker) createSession(w http.ResponseWriter, r *http.Request) {
	if _, ok := userToken(w, r); !ok {
		return
	}
	// TODO: find the user by token and store a new random session ID for them.
	common.NotImplemented(w, "creating a session")
}

// verify tells the gateway whether the user may use the chat session: 200 yes,
// 401 not logged in, 403 not their session.
func (wk *worker) verify(w http.ResponseWriter, r *http.Request) {
	if _, ok := userToken(w, r); !ok {
		return
	}
	if r.URL.Query().Get("session_id") == "" {
		badRequest(w, "session_id is required")
		return
	}
	// TODO: check that the token is still valid and the session is this user's.
	// Until then this must not answer 200: the gateway would let anyone in.
	common.NotImplemented(w, "checking a session")
}

// readCredentials returns the email and password in the body. If they are not
// there it answers the request itself and returns false.
func readCredentials(w http.ResponseWriter, r *http.Request) (credentials, bool) {
	var c credentials
	if !common.ReadJSON(w, r, maxBody, &c) {
		return c, false
	}
	if c.Email == "" || c.Password == "" {
		badRequest(w, "email and password are required")
		return c, false
	}
	return c, true
}

// userToken returns the token in the cookie. If there is none it answers the
// request itself and returns false.
func userToken(w http.ResponseWriter, r *http.Request) (string, bool) {
	c, err := r.Cookie(session.CookieName)
	if err != nil || c.Value == "" {
		common.WriteError(w, config.OpenAI, http.StatusUnauthorized, "authentication_error", "user is not logged in")
		return "", false
	}
	return c.Value, true
}

func badRequest(w http.ResponseWriter, msg string) {
	common.WriteError(w, config.OpenAI, http.StatusBadRequest, "invalid_request_error", msg)
}
