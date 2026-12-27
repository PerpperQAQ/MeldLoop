package repo

import (
	"sync"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestLFP02PasswordFallback(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	u, err := s.CreateLocalAccount("password-regression", "correct-password", false)
	if err != nil {
		t.Fatal(err)
	}
	// Concurrent first checks exercise lazy initialization under the race detector.
	var wg sync.WaitGroup
	for _, check := range []struct {
		id       int64
		password string
		want     bool
	}{{u.ID, "correct-password", true}, {u.ID, "wrong-password", false}, {-1, "unused-account-password", false}, {-2, "other-password", false}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := s.CheckLocalPassword(check.id, check.password); got != check.want {
				t.Errorf("password check for user %d: got %v, want %v", check.id, got, check.want)
			}
		}()
	}
	wg.Wait()
	hash, err := dummyPasswordHash()
	if err != nil {
		t.Fatal(err)
	}
	if cost, err := bcrypt.Cost(hash); err != nil || cost != bcrypt.DefaultCost {
		t.Fatalf("fallback password cost = %d, error = %v", cost, err)
	}
}
