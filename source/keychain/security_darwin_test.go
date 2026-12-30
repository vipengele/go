//go:build darwin

package keychain_test

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/keychain"
)

// The tests of this file run the real security on a keychain file of their own. None of them skips:
// CI counts a skipped test as a failure. They do not run in parallel, because creating and deleting a
// keychain both rewrite the user's search list.

// testContext bounds a test, since security waits for an answer when macOS asks the user something.
func testContext(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)

	return ctx
}

// newKeychain creates an unlocked keychain file, deleted when the test ends, and returns its path.
func newKeychain(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "with space.keychain-db")

	if out, err := exec.CommandContext(testContext(t), "/usr/bin/security", "create-keychain", "-p", "test", path).CombinedOutput(); err != nil {
		t.Fatalf("create-keychain: %v: %s", err, out)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		if out, err := exec.CommandContext(ctx, "/usr/bin/security", "delete-keychain", path).CombinedOutput(); err != nil {
			t.Errorf("delete-keychain: %v: %s", err, out)
		}
	})

	return path
}

func newStore(t *testing.T) *keychain.Store {
	t.Helper()

	s, err := keychain.New(keychain.WithFile(newKeychain(t)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return s
}

func assertStored(t *testing.T, s *keychain.Store, service, account, want string) {
	t.Helper()

	got, err := s.Get(testContext(t), service, account)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	if got != want {
		t.Errorf("Get = %q, want %q", got, want)
	}
}

func TestKeychainSetsReplacesReadsAndDeletes(t *testing.T) {
	s := newStore(t)

	for name, value := range values() {
		t.Run(name, func(t *testing.T) {
			ctx := testContext(t)
			service := "service of " + name

			if err := s.Set(ctx, service, "acct", value); err != nil {
				t.Fatalf("Set: %v", err)
			}

			assertStored(t, s, service, "acct", value)

			if err := s.Set(ctx, service, "acct", "between"); err != nil {
				t.Fatalf("Set over a value: %v", err)
			}

			assertStored(t, s, service, "acct", "between")

			if err := s.Set(ctx, service, "acct", value); err != nil {
				t.Fatalf("Set over a value: %v", err)
			}

			assertStored(t, s, service, "acct", value)

			if err := s.Delete(ctx, service, "acct"); err != nil {
				t.Fatalf("Delete: %v", err)
			}

			if _, err := s.Get(ctx, service, "acct"); !errors.Is(err, keychain.ErrNotFound) {
				t.Errorf("Get after Delete = %v, want ErrNotFound", err)
			}
		})
	}
}

func TestKeychainReportsAMissingItem(t *testing.T) {
	s, ctx := newStore(t), testContext(t)

	if _, err := s.Get(ctx, "svc", "acct"); !errors.Is(err, keychain.ErrNotFound) {
		t.Errorf("Get = %v, want ErrNotFound", err)
	}

	if err := s.Delete(ctx, "svc", "acct"); !errors.Is(err, keychain.ErrNotFound) {
		t.Errorf("Delete = %v, want ErrNotFound", err)
	}
}

func TestKeychainTakesTheLongestAndOddestNames(t *testing.T) {
	s := newStore(t)
	value := strings.Repeat("\xff", keychain.MaxValueLen)
	long := strings.Repeat("n", keychain.MaxNameLen)

	names := [][2]string{{long, long}, {"-s", "-a"}, {"it's a 'service'", " é #;$(id) "}}
	for i, n := range names {
		if err := s.Set(testContext(t), n[0], n[1], value[i:]); err != nil {
			t.Fatalf("Set(%q, %q): %v", n[0], n[1], err)
		}
	}

	for i, n := range names {
		assertStored(t, s, n[0], n[1], value[i:])
	}
}

// Set learns of a failure from the exit status alone, so interactive mode has to exit with the status
// of its command.
func TestInteractiveModeExitsWithTheStatusOfItsCommand(t *testing.T) {
	cmd := exec.CommandContext(testContext(t), "/usr/bin/security", "-i")
	cmd.Stdin = strings.NewReader(`find-generic-password -s "svc" -a "acct" "` + newKeychain(t) + "\"\n")

	err := cmd.Run()

	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exit.ExitCode() != keychain.ExitNotFound {
		t.Errorf("security -i = %v, want exit status %d", err, keychain.ExitNotFound)
	}
}

func TestKeychainHonoursADoneContext(t *testing.T) {
	s := newStore(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := s.Set(ctx, "svc", "acct", "v"); !errors.Is(err, context.Canceled) {
		t.Errorf("Set = %v, want %v", err, context.Canceled)
	}
}
