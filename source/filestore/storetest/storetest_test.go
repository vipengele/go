package storetest_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/filestore"
	"go.vipengele.org/filestore/memstore"
	"go.vipengele.org/filestore/storetest"
)

// brokenEnv names the defect TestBrokenStore gives its store. TestBrokenStore runs only in the
// child process TestSuiteFailsABrokenStore starts, since a failing suite fails its own test.
const brokenEnv = "STORETEST_BROKEN"

// brokenStore is a memstore with one defect, named by mode.
type brokenStore struct {
	*memstore.Store
	mode    string
	deleted []string
}

func (s *brokenStore) Read(ctx context.Context, name, ifVersion string) (filestore.File, error) {
	if s.mode == "read-fails" {
		return filestore.File{}, fmt.Errorf("read %q refused", name)
	}
	return s.Store.Read(ctx, name, ifVersion)
}

func (s *brokenStore) List(ctx context.Context, prefix string) ([]string, error) {
	names, err := s.Store.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	switch {
	case s.mode == "unsorted-prefixed" && prefix != "",
		s.mode == "unsorted-all" && prefix == "":
		slices.Reverse(names)
	case s.mode == "empty-lists-all" && len(names) == 0:
		return s.Store.List(ctx, "")
	case s.mode == "delete-keeps-listing":
		names = slices.Sorted(slices.Values(append(names, s.deleted...)))
	}
	return names, nil
}

func (s *brokenStore) Delete(name string) {
	switch s.mode {
	case "delete-noop":
	case "delete-keeps-listing":
		s.deleted = append(s.deleted, name)
		s.Store.Delete(name)
	default:
		s.Store.Delete(name)
	}
}

func TestBrokenStore(t *testing.T) {
	mode := os.Getenv(brokenEnv)
	if mode == "" {
		t.Skip("runs only in the child process of TestSuiteFailsABrokenStore")
	}
	storetest.Run(t, func(*testing.T) (filestore.Store, storetest.Writer) {
		s := &brokenStore{Store: memstore.New(), mode: mode}
		return s, s
	})
}

// callLine returns the 1-based line of storetest.go holding call, so a failure can be checked
// against the line of the case that reports it.
func callLine(t *testing.T, call string) int {
	t.Helper()
	src, err := os.ReadFile("storetest.go")
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(src), "\n") {
		if strings.Contains(line, call) {
			return i + 1
		}
	}
	t.Fatalf("storetest.go holds no line with %q", call)
	return 0
}

func TestSuiteFailsABrokenStore(t *testing.T) {
	for _, tc := range []struct {
		mode, failingCase, reportedAt string
	}{
		{"unsorted-prefixed", "list_by_prefix", `assertList(t, s, "b/"`},
		{"unsorted-all", "list_by_prefix", `assertList(t, s, "", []string{"a/1"`},
		{"empty-lists-all", "list_by_prefix", `assertList(t, s, "z"`},
		{"delete-noop", "deleted_name", ""},
		{"delete-keeps-listing", "deleted_name", `assertList(t, s, "", []string{"b"})`},
		{"read-fails", "version_changes_with_content", `first := mustRead(`},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBrokenStore$", "-test.count=1") //nolint:gosec // the test binary itself
			cmd.Env = append(os.Environ(), brokenEnv+"="+tc.mode)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("suite passed against a store with defect %s:\n%s", tc.mode, out)
			}
			if !strings.Contains(string(out), "--- FAIL: TestBrokenStore/"+tc.failingCase+" ") {
				t.Fatalf("case %s did not fail:\n%s", tc.failingCase, out)
			}
			if tc.reportedAt == "" {
				return
			}
			at := fmt.Sprintf("storetest.go:%d:", callLine(t, tc.reportedAt))
			if !strings.Contains(string(out), at) {
				t.Fatalf("failure not reported at %s:\n%s", at, out)
			}
		})
	}
}
