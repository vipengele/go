package keychain_test

import (
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/keychain"
)

// values are secrets a command line could mangle, and the ends of the allowed length.
func values() map[string]string {
	every := make([]byte, 256)
	for i := range every {
		every[i] = byte(i)
	}

	return map[string]string{
		"empty":        "",
		"plain":        "s3cret",
		"quotes":       `a"b'c"`,
		"spaces":       "  a b\tc  ",
		"backslashes":  `\a\\b\`,
		"newlines":     "a\nb\r\n\n",
		"injection":    "x\" \ndelete-keychain\n",
		"dash":         "-w",
		"every byte":   string(every),
		"at the bound": strings.Repeat("\xff", keychain.MaxValueLen),
	}
}

// call is one run of security.
type call struct {
	stdin string
	args  []string
}

// fake answers every run of security with stdout and status and records the runs. The first runs exit
// with statuses, one each, in place of status.
type fake struct {
	stdout   string
	status   int
	statuses []int
	calls    []call
}

func (f *fake) store(t *testing.T, opts ...keychain.Option) *keychain.Store {
	t.Helper()

	s, err := keychain.New(append(opts, keychain.WithRun(func(stdin string, args []string) (string, int) {
		f.calls = append(f.calls, call{stdin: stdin, args: args})

		if n := len(f.calls) - 1; n < len(f.statuses) {
			return f.stdout, f.statuses[n]
		}

		return f.stdout, f.status
	}))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return s
}

func (f *fake) only(t *testing.T) call {
	t.Helper()

	if len(f.calls) != 1 {
		t.Fatalf("security ran %d times, want 1", len(f.calls))
	}

	return f.calls[0]
}

// splitLine splits a line into arguments as split_line of Apple's security.c does, for the subset of
// its states a line without backslashes and single quotes reaches.
func splitLine(line string) []string {
	var args []string

	for line = strings.TrimLeft(line, " "); line != ""; line = strings.TrimLeft(line, " ") {
		end := " "
		if line[0] == '"' {
			line, end = line[1:], `"`
		}

		arg, rest, _ := strings.Cut(line, end)
		args, line = append(args, arg), rest
	}

	return args
}

func TestSetSendsTheValueEncodedOnStandardInput(t *testing.T) {
	t.Parallel()

	for name, value := range values() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := &fake{}
			if err := f.store(t, keychain.WithFile("/tmp/my dir/k.keychain-db")).Set(t.Context(), "my 'service'", "-a é", value); err != nil {
				t.Fatalf("Set: %v", err)
			}

			got := f.only(t)
			if !slices.Equal(got.args, []string{"-i"}) {
				t.Errorf("arguments = %q, want -i alone", got.args)
			}

			line, rest, ended := strings.Cut(got.stdin, "\n")
			if !ended || rest != "" {
				t.Fatalf("standard input is not one line that a newline ends: %q", got.stdin)
			}

			want := []string{
				"add-generic-password", "-U", "-s", "my 'service'", "-a", "-a é",
				"-w", "base64:" + base64.StdEncoding.EncodeToString([]byte(value)), "/tmp/my dir/k.keychain-db",
			}
			if args := splitLine(line); !slices.Equal(args, want) {
				t.Errorf("command = %q, want %q", args, want)
			}
		})
	}
}

func TestSetWithoutAFileNamesNone(t *testing.T) {
	t.Parallel()

	f := &fake{}
	if err := f.store(t).Set(t.Context(), "svc", "acct", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	if got, want := f.only(t).stdin, "add-generic-password -U -s \"svc\" -a \"acct\" -w base64:dg==\n"; got != want {
		t.Errorf("command = %q, want %q", got, want)
	}
}

func TestSetRunsAgainAfterADuplicateItem(t *testing.T) {
	t.Parallel()

	f := &fake{statuses: []int{keychain.ExitDuplicate}}
	if err := f.store(t).Set(t.Context(), "svc", "acct", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	if len(f.calls) != 2 || f.calls[0].stdin != f.calls[1].stdin || !slices.Equal(f.calls[0].args, f.calls[1].args) {
		t.Errorf("runs = %q, want the same command twice", f.calls)
	}
}

func TestSetRunsNoThirdTimeOnADuplicateItem(t *testing.T) {
	t.Parallel()

	f := &fake{status: keychain.ExitDuplicate}
	if err := f.store(t).Set(t.Context(), "svc", "acct", "v"); err == nil {
		t.Error("Set succeeded")
	}

	if len(f.calls) != 2 {
		t.Errorf("security ran %d times, want 2", len(f.calls))
	}
}

func TestTheLongestCommandIsWellUnderTheLimit(t *testing.T) {
	t.Parallel()

	name := strings.Repeat("n", keychain.MaxNameLen)
	path := "/" + strings.Repeat("p", keychain.MaxFileLen-1)

	f := &fake{}
	if err := f.store(t, keychain.WithFile(path)).Set(t.Context(), name, name, strings.Repeat("v", keychain.MaxValueLen)); err != nil {
		t.Fatalf("Set: %v", err)
	}

	if got, limit := len(f.only(t).stdin), keychain.MaxLineLen-256; got > limit {
		t.Errorf("the longest command is %d bytes, want at most %d", got, limit)
	}
}

func TestGetAndDeleteUsePlainArguments(t *testing.T) {
	t.Parallel()

	const file = "/tmp/k.keychain-db"

	f := &fake{stdout: "base64:djEK\n"}
	s := f.store(t, keychain.WithFile(file))

	value, err := s.Get(t.Context(), "svc", "acct")
	if err != nil || value != "v1\n" {
		t.Errorf("Get = %q, %v, want %q", value, err, "v1\n")
	}

	if err := s.Delete(t.Context(), "svc", "acct"); err != nil {
		t.Errorf("Delete: %v", err)
	}

	want := [][]string{
		{"find-generic-password", "-s", "svc", "-a", "acct", "-w", file},
		{"delete-generic-password", "-s", "svc", "-a", "acct", file},
	}
	for i, c := range f.calls {
		if !slices.Equal(c.args, want[i]) || c.stdin != "" {
			t.Errorf("run %d = %q with input %q, want %q with none", i, c.args, c.stdin, want[i])
		}
	}
}

func TestOnlyTheStatusOfAMissingItemIsNotFound(t *testing.T) {
	t.Parallel()

	for status, want := range map[int]bool{keychain.ExitNotFound: true, 1: false, 36: false, -1: false} {
		s := (&fake{status: status}).store(t)

		value, err := s.Get(t.Context(), "svc", "acct")
		if value != "" || err == nil || errors.Is(err, keychain.ErrNotFound) != want {
			t.Errorf("Get with exit status %d = %q, %v, want no value and ErrNotFound: %t", status, value, err, want)
		}

		err = s.Delete(t.Context(), "svc", "acct")
		if err == nil || errors.Is(err, keychain.ErrNotFound) != want {
			t.Errorf("Delete with exit status %d = %v, want ErrNotFound: %t", status, err, want)
		}
	}
}

func TestErrorsHoldNoStoredValue(t *testing.T) {
	t.Parallel()

	const secret = "hunter2hunter2"

	assertHidden := func(what string, err error) {
		t.Helper()

		if err == nil {
			t.Errorf("%s: no error", what)
		} else if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), base64.StdEncoding.EncodeToString([]byte(secret))) {
			t.Errorf("%s: the error quotes the value: %v", what, err)
		}
	}

	assertHidden("failed set", (&fake{status: 1}).store(t).Set(t.Context(), "svc", "acct", secret))
	assertHidden("long value", (&fake{}).store(t).Set(t.Context(), "svc", "acct", strings.Repeat(secret, keychain.MaxValueLen)))

	for _, stored := range []string{secret, "base64:" + secret + "!", ""} {
		value, err := (&fake{stdout: stored + "\n"}).store(t).Get(t.Context(), "svc", "acct")
		assertHidden("value of another program", err)

		if value != "" {
			t.Errorf("Get returned %q beside its error", value)
		}
	}
}

func TestUnusableInputNeverReachesSecurity(t *testing.T) {
	t.Parallel()

	f := &fake{}
	s := f.store(t)

	for _, name := range []string{"", `a"b`, `a\b`, "a\nb", "a\rb", "a\x00b", strings.Repeat("n", keychain.MaxNameLen+1)} {
		for _, names := range [][2]string{{name, "acct"}, {"svc", name}} {
			if err := s.Set(t.Context(), names[0], names[1], "v"); err == nil {
				t.Errorf("Set(%q, %q) succeeded", names[0], names[1])
			}

			if value, err := s.Get(t.Context(), names[0], names[1]); err == nil || value != "" {
				t.Errorf("Get(%q, %q) = %q, %v, want an error alone", names[0], names[1], value, err)
			}

			if err := s.Delete(t.Context(), names[0], names[1]); err == nil {
				t.Errorf("Delete(%q, %q) succeeded", names[0], names[1])
			}
		}
	}

	if err := s.Set(t.Context(), "svc", "acct", strings.Repeat("v", keychain.MaxValueLen+1)); err == nil {
		t.Error("Set of a value over the bound succeeded")
	}

	if len(f.calls) != 0 {
		t.Errorf("security ran %d times, want none", len(f.calls))
	}
}

func TestNewRefusesAnUnusableFile(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"", "login.keychain", "/a\"b", `/a\b`, "/a\nb", "/" + strings.Repeat("p", keychain.MaxFileLen)} {
		if _, err := keychain.New(keychain.WithFile(path)); err == nil {
			t.Errorf("New with the file %q succeeded", path)
		}
	}
}
