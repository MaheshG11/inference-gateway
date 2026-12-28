package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/mail"
	"time"

	"inference-gateway/internal/common"
	"inference-gateway/internal/config"
	"inference-gateway/internal/password"
	"inference-gateway/internal/session"
	"inference-gateway/internal/token"
	"inference-gateway/internal/userdb"
)

const (
	maxBody  = 64 << 10
	maxEmail = 254 // the longest address that mail servers accept
	// loginLifetime is how long a login lasts, whether it is used or not.
	loginLifetime = 7 * 24 * time.Hour
)

// userStore is what the handlers need from userdb.Store. Tests use a fake one.
type userStore interface {
	Create(ctx context.Context, email, passwordHash string) (userdb.User, error)
	GetByEmail(ctx context.Context, email string) (userdb.User, error)
	AddLogin(ctx context.Context, userID string, tokenHash []byte, lifetime time.Duration) error
	UserByToken(ctx context.Context, tokenHash []byte) (userID string, left time.Duration, err error)
	DeleteLogin(ctx context.Context, tokenHash []byte) error
}

// worker holds what the handlers share.
type worker struct {
	users userStore
}

// newHandler returns the auth node's routes. The gateway passes the POST routes on
// from clients, and calls verify itself.
func newHandler(users userStore) http.Handler {
	wk := &worker{users: users}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/auth/signup", wk.signup)
	mux.HandleFunc("POST /v1/auth/login", wk.login)
	mux.HandleFunc("POST /v1/auth/logout", wk.logout)
	mux.HandleFunc("GET /v1/auth/verify", wk.verify)
	return mux
}

type credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// signup creates a user and answers 201 with {"user_id": "..."}. It does not log
// them in.
func (wk *worker) signup(w http.ResponseWriter, r *http.Request) {
	c, ok := readCredentials(w, r)
	if !ok {
		return
	}
	hash, err := password.Hash(r.Context(), c.Password)
	if errors.Is(err, password.ErrTooShort) {
		badRequest(w, err.Error())
		return
	}
	if err != nil {
		failed(w, r, "sign-up", err)
		return
	}
	user, err := wk.users.Create(r.Context(), c.Email, hash)
	if errors.Is(err, userdb.ErrEmailTaken) {
		common.WriteError(w, config.OpenAI, http.StatusConflict, "invalid_request_error", err.Error())
		return
	}
	if err != nil {
		failed(w, r, "sign-up", err)
		return
	}
	common.WriteJSON(w, http.StatusCreated, map[string]string{"user_id": user.ID})
}

// login checks the password, sets the user_token cookie and answers 200 with
// {"user_id": "..."}. The answer does not reveal whether it was the email or the
// password that was wrong, or that the user is blocked.
func (wk *worker) login(w http.ResponseWriter, r *http.Request) {
	c, ok := readCredentials(w, r)
	if !ok {
		return
	}
	// TODO: limit how often a password can be guessed.
	user, err := wk.checkPassword(r.Context(), c)
	if old, cookieErr := r.Cookie(session.CookieName); err == nil && cookieErr == nil {
		// The new cookie replaces the old one on this device. Its login must end before
		// the new one is added, or that could push out another device instead.
		err = wk.users.DeleteLogin(r.Context(), token.Hash(old.Value))
	}
	tok := token.New()
	if err == nil {
		err = wk.users.AddLogin(r.Context(), user.ID, token.Hash(tok), loginLifetime)
	}
	if errors.Is(err, userdb.ErrNotFound) {
		common.WriteError(w, config.OpenAI, http.StatusUnauthorized, "authentication_error", "email or password is wrong")
		return
	}
	if err != nil {
		failed(w, r, "login", err)
		return
	}
	setCookie(w, tok, int(loginLifetime/time.Second))
	common.WriteJSON(w, http.StatusOK, map[string]string{"user_id": user.ID})
}

// checkPassword returns the user with these credentials, or userdb.ErrNotFound.
func (wk *worker) checkPassword(ctx context.Context, c credentials) (userdb.User, error) {
	user, err := wk.users.GetByEmail(ctx, c.Email)
	if errors.Is(err, userdb.ErrNotFound) {
		// Answering at once would reveal that the email has no account.
		if err := password.Pretend(ctx, c.Password); err != nil {
			return userdb.User{}, err
		}
		return userdb.User{}, userdb.ErrNotFound
	}
	if err != nil {
		return userdb.User{}, err
	}
	matches, err := password.Matches(ctx, c.Password, user.PasswordHash)
	if err != nil {
		return userdb.User{}, err
	}
	if !matches {
		return userdb.User{}, userdb.ErrNotFound
	}
	return user, nil
}

// logout ends the login that the cookie belongs to and removes the cookie.
func (wk *worker) logout(w http.ResponseWriter, r *http.Request) {
	tok, ok := userToken(w, r)
	if !ok {
		return
	}
	if err := wk.users.DeleteLogin(r.Context(), token.Hash(tok)); err != nil {
		failed(w, r, "logout", err)
		return
	}
	setCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

// verify tells the gateway who is logged in: 200 with a session.Answer, or 401.
func (wk *worker) verify(w http.ResponseWriter, r *http.Request) {
	tok, ok := userToken(w, r)
	if !ok {
		return
	}
	userID, left, err := wk.users.UserByToken(r.Context(), token.Hash(tok))
	if errors.Is(err, userdb.ErrNoLogin) {
		notLoggedIn(w)
		return
	}
	if err != nil {
		failed(w, r, "checking a login", err)
		return
	}
	common.WriteJSON(w, http.StatusOK, session.Answer{UserID: userID, ExpiresIn: int64(left / time.Second)})
}

// setCookie stores the token in the browser for maxAge seconds; -1 removes it.
func setCookie(w http.ResponseWriter, tok string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: session.CookieName, Value: tok, Path: "/", MaxAge: maxAge,
		HttpOnly: true,                 // scripts on the page cannot read it
		Secure:   true,                 // only sent over HTTPS, or to localhost
		SameSite: http.SameSiteLaxMode, // other sites cannot send requests with it
	})
}

// readCredentials returns the email and password in the body. If they are not
// there or the email is not valid, it answers the request itself and returns false.
func readCredentials(w http.ResponseWriter, r *http.Request) (credentials, bool) {
	var c credentials
	if !common.ReadJSON(w, r, maxBody, &c) {
		return c, false
	}
	if c.Email == "" || c.Password == "" {
		badRequest(w, "email and password are required")
		return c, false
	}
	if !validEmail(c.Email) {
		badRequest(w, "email is not a valid address")
		return c, false
	}
	return c, true
}

// userToken returns the token in the cookie. If there is none it answers the
// request itself and returns false.
func userToken(w http.ResponseWriter, r *http.Request) (string, bool) {
	c, err := r.Cookie(session.CookieName)
	if err != nil || c.Value == "" {
		notLoggedIn(w)
		return "", false
	}
	return c.Value, true
}

func notLoggedIn(w http.ResponseWriter) {
	common.WriteError(w, config.OpenAI, http.StatusUnauthorized, "authentication_error", "user is not logged in")
}

// validEmail accepts a plain address such as a@b.c, without a display name. Only an
// email to it could show whether it exists.
func validEmail(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && len(s) <= maxEmail
}

// failed answers a request that broke off through no fault of the client. The
// reason goes to the log only.
func failed(w http.ResponseWriter, r *http.Request, what string, err error) {
	if r.Context().Err() != nil { // client went away
		return
	}
	slog.Error(what+" failed", "error", err)
	common.WriteError(w, config.OpenAI, http.StatusInternalServerError, "api_error", what+" failed")
}

func badRequest(w http.ResponseWriter, msg string) {
	common.WriteError(w, config.OpenAI, http.StatusBadRequest, "invalid_request_error", msg)
}
