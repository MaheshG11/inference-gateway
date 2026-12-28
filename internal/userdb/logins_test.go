package userdb

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func newUser(t *testing.T, s *Store, email string) User {
	t.Helper()
	u, err := s.Create(t.Context(), email, "hash")
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func addLogin(t *testing.T, s *Store, u User, token string, lifetime time.Duration) {
	t.Helper()
	if err := s.AddLogin(t.Context(), u.ID, []byte(token), lifetime); err != nil {
		t.Fatal(err)
	}
}

// checkLogin expects token to belong to u, or to no one if u is nil.
func checkLogin(t *testing.T, s *Store, token string, u *User) {
	t.Helper()
	id, _, err := s.UserByToken(t.Context(), []byte(token))
	if u == nil && !errors.Is(err, ErrNoLogin) {
		t.Errorf("%s: got %q, %v; want ErrNoLogin", token, id, err)
	}
	if u != nil && (id != u.ID || err != nil) {
		t.Errorf("%s: got %q, %v; want %q", token, id, err, u.ID)
	}
}

func TestLoginsHaveTheirOwnExpiry(t *testing.T) {
	s := newStore(t)
	ann := newUser(t, s, "ann@example.com")
	addLogin(t, s, ann, "short", 300*time.Millisecond)
	addLogin(t, s, ann, "week", 7*24*time.Hour)
	for token, want := range map[string]time.Duration{"short": 300 * time.Millisecond, "week": 7 * 24 * time.Hour} {
		if _, left, err := s.UserByToken(t.Context(), []byte(token)); err != nil || left > want || left < want-250*time.Millisecond {
			t.Errorf("%s: %v left, %v; want almost %v", token, left, err, want)
		}
	}
	time.Sleep(350 * time.Millisecond)
	checkLogin(t, s, "short", nil)
	checkLogin(t, s, "week", &ann)
	if err := s.AddLogin(t.Context(), ann.ID, []byte("x"), 0); err == nil {
		t.Error("no error for a login without a lifetime")
	}
}

func TestOldestLoginIsDropped(t *testing.T) {
	s := newStore(t)
	ann, bob := newUser(t, s, "ann@example.com"), newUser(t, s, "bob@example.com")
	addLogin(t, s, bob, "bob", time.Hour) // older than all of hers, but not hers
	for i := range MaxLogins {
		// The oldest one lasts longest: only the login time counts.
		addLogin(t, s, ann, fmt.Sprint(i), time.Duration(MaxLogins-i)*time.Hour)
	}
	checkLogin(t, s, "0", &ann)
	addLogin(t, s, ann, "new", time.Hour)
	checkLogin(t, s, "0", nil)
	for _, token := range []string{"1", "2", "3", "4", "new"} {
		checkLogin(t, s, token, &ann)
	}
	checkLogin(t, s, "bob", &bob)
}

func TestExpiredLoginMakesRoomFirst(t *testing.T) {
	s := newStore(t)
	ann := newUser(t, s, "ann@example.com")
	for i := range MaxLogins - 1 {
		addLogin(t, s, ann, fmt.Sprint(i), time.Hour)
	}
	addLogin(t, s, ann, "short", time.Millisecond)
	time.Sleep(10 * time.Millisecond)
	addLogin(t, s, ann, "new", time.Hour)
	checkLogin(t, s, "0", &ann) // the oldest, but there was room
	checkLogin(t, s, "new", &ann)
}

func TestLoginsAtTheSameTime(t *testing.T) {
	s := newStore(t)
	ann := newUser(t, s, "ann@example.com")
	var wg sync.WaitGroup
	for i := range 30 {
		wg.Go(func() {
			if err := s.AddLogin(t.Context(), ann.ID, fmt.Append(nil, i), time.Hour); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var n int
	if err := s.db.QueryRow(t.Context(), "SELECT count(*) FROM login_sessions").Scan(&n); err != nil || n != MaxLogins {
		t.Errorf("got %d logins, %v; want %d", n, err, MaxLogins)
	}
}

func TestLoginEnds(t *testing.T) {
	s := newStore(t)
	ann, bob := newUser(t, s, "ann@example.com"), newUser(t, s, "bob@example.com")
	addLogin(t, s, ann, "phone", time.Hour)
	addLogin(t, s, ann, "laptop", time.Hour)
	addLogin(t, s, bob, "bob", time.Hour)
	for range 2 { // logging out twice is fine
		if err := s.DeleteLogin(t.Context(), []byte("phone")); err != nil {
			t.Error(err)
		}
	}
	checkLogin(t, s, "phone", nil)
	checkLogin(t, s, "laptop", &ann)

	ann.Active = false // blocked
	if _, err := s.Update(t.Context(), ann); err != nil {
		t.Fatal(err)
	}
	checkLogin(t, s, "laptop", nil)
	if err := s.Delete(t.Context(), bob.ID); err != nil {
		t.Fatal(err)
	}
	checkLogin(t, s, "bob", nil)
	for _, id := range []string{ann.ID, bob.ID, "not an ID"} { // blocked, deleted, never existed
		if err := s.AddLogin(t.Context(), id, []byte("x"), time.Hour); !errors.Is(err, ErrNotFound) {
			t.Errorf("login for %q: got %v, want ErrNotFound", id, err)
		}
	}
}
