package userdb

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"inference-gateway/internal/postgres"
)

// newStore returns a store with an empty table in its own Postgres schema, so
// tests never touch other data in the database.
func newStore(t *testing.T) *Store {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	admin, err := postgres.Connect(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	name := "test_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec(t.Context(), "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// t.Context() is already cancelled here.
		if _, err := admin.Exec(context.Background(), "DROP SCHEMA "+name+" CASCADE"); err != nil {
			t.Error(err)
		}
	})

	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	db, err := postgres.Connect(t.Context(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	s := New(db)
	for range 2 { // the second time must change nothing
		if err := s.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestCreateReadUpdateDelete(t *testing.T) {
	s, ctx := newStore(t), t.Context()
	u, err := s.Create(ctx, "Ann@x.org", "hash1")
	if err != nil {
		t.Fatal(err)
	}
	if u.ID == "" || u.Email != "Ann@x.org" || u.PasswordHash != "hash1" || !u.Active || u.CreatedAt.IsZero() {
		t.Errorf("created %+v", u)
	}
	if got, err := s.GetByID(ctx, u.ID); err != nil || got != u {
		t.Errorf("by ID: got %+v, %v", got, err)
	}
	if got, err := s.GetByEmail(ctx, "ann@X.org"); err != nil || got != u {
		t.Errorf("by email: got %+v, %v", got, err)
	}

	other, err := s.Create(ctx, "bob@x.org", "hash")
	if err != nil {
		t.Fatal(err)
	}
	u.Email, u.PasswordHash, u.Active = "new@x.org", "hash2", false
	got, err := s.Update(ctx, u)
	if err != nil || got.Email != u.Email || got.PasswordHash != "hash2" || got.Active || !got.UpdatedAt.After(u.UpdatedAt) || got.CreatedAt != u.CreatedAt {
		t.Errorf("updated %+v, %v", got, err)
	}
	if saved, err := s.GetByID(ctx, u.ID); err != nil || saved != got {
		t.Errorf("after update: got %+v, %v", saved, err)
	}

	if err := s.Delete(ctx, u.ID); err != nil {
		t.Error(err)
	}
	if _, err := s.GetByID(ctx, u.ID); err != ErrNotFound {
		t.Errorf("after delete: got %v", err)
	}
	if got, err := s.GetByID(ctx, other.ID); err != nil || got != other {
		t.Errorf("the other user changed: %+v, %v", got, err)
	}
}

func TestMissingUser(t *testing.T) {
	s, ctx := newStore(t), t.Context()
	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "not-a-uuid", ""} {
		_, getErr := s.GetByID(ctx, id)
		_, updateErr := s.Update(ctx, User{ID: id})
		for _, err := range []error{getErr, updateErr, s.Delete(ctx, id)} {
			if err != ErrNotFound {
				t.Errorf("ID %q: got %v, want ErrNotFound", id, err)
			}
		}
	}
	// The quote must be data, not part of the query.
	if _, err := s.GetByEmail(ctx, "x' OR '1'='1"); err != ErrNotFound {
		t.Errorf("by email: got %v", err)
	}
}

func TestEmailIsUnique(t *testing.T) {
	s, ctx := newStore(t), t.Context()
	var created, taken atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			email := "ann@x.org"
			if i%2 == 0 {
				email = "ANN@x.org"
			}
			switch _, err := s.Create(ctx, email, "h"); {
			case err == nil:
				created.Add(1)
			case errors.Is(err, ErrEmailTaken):
				taken.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if created.Load() != 1 || taken.Load() != 19 {
		t.Errorf("created %d, refused %d, want 1 and 19", created.Load(), taken.Load())
	}
	bob, err := s.Create(ctx, "bob@x.org", "h")
	if err != nil {
		t.Fatal(err)
	}
	bob.Email = "Ann@x.org"
	if _, err := s.Update(ctx, bob); err != ErrEmailTaken {
		t.Errorf("update to a used email: got %v", err)
	}
}
