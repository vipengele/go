package keychain

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// The longest inputs a Store takes, in bytes. Together they make a command of less than 3900 bytes.
// security cuts a longer line than maxLineLen and runs the rest as another command, which it then
// quotes in its output.
const (
	// MaxValueLen is the length of the longest secret.
	MaxValueLen = 2048
	// MaxNameLen is the length of the longest service and of the longest account.
	MaxNameLen = 128
	// MaxFileLen is the length of the longest path WithFile takes.
	MaxFileLen = 512
)

// maxLineLen is the longest line, without its newline, that `security -i` reads whole: MAX_LINE_LEN
// is 4096 in Apple's SecurityTool/macOS/security.c, and readline in SecurityTool/sharedTool/readline.c
// keeps one byte of it for the terminating NUL.
const maxLineLen = 4095

// valuePrefix marks a stored value as base64 this package wrote.
const valuePrefix = "base64:"

// exitNotFound is the exit status of security for a missing item: the low byte of
// errSecItemNotFound, -25300.
const exitNotFound = 44

// exitDuplicate is the exit status of security for an item that is already there: the low byte of
// errSecDuplicateItem, -25299.
const exitDuplicate = 45

var (
	// ErrNotFound is wrapped by the error of Get and Delete when there is no such secret.
	ErrNotFound = errors.New("secret not found")

	// ErrUnsupported is wrapped by every error of Set, Get and Delete on a system other than macOS.
	ErrUnsupported = errors.New("the keychain is only supported on macOS")
)

// exitError is the status security exited with, when it is not 0.
type exitError int

func (e exitError) Error() string {
	return fmt.Sprintf("security exited with status %d", int(e))
}

// runFunc runs security with args and stdin and returns its standard output. Its error is an
// exitError when security ran and failed, and never holds what security printed.
type runFunc func(ctx context.Context, stdin string, args ...string) (stdout string, err error)

// Store keeps secrets in the macOS Keychain. New makes one. It is safe for concurrent use.
type Store struct {
	file string  // empty for the user's own keychains
	run  runFunc // nil on a system without a Keychain
}

// Option configures the Store New returns.
type Option func(*Store) error

// WithFile makes the Store use the keychain file at path alone, instead of the user's own keychains.
// The path is absolute, at most MaxFileLen bytes long, and holds no control character, double quote or
// backslash. The file must exist: the Store creates none.
func WithFile(path string) Option {
	return func(s *Store) error {
		// security looks a relative name up among the user's keychains.
		if !strings.HasPrefix(path, "/") {
			return errors.New("the path of the keychain file is not absolute")
		}

		if err := checkQuotable("path of the keychain file", path, MaxFileLen); err != nil {
			return err
		}

		s.file = path

		return nil
	}
}

// New returns a Store on the user's own keychains, or on the file WithFile names. It fails only on an
// option it cannot use and does not touch the Keychain.
func New(opts ...Option) (*Store, error) {
	s := &Store{run: platformRun()}

	for _, opt := range opts {
		if err := opt(s); err != nil {
			return nil, fmt.Errorf("keychain: %w", err)
		}
	}

	return s, nil
}

// Set stores value under service and account and replaces the value that is there. The value is any
// string of at most MaxValueLen bytes. The service and the account are 1 to MaxNameLen bytes long and
// hold no control character, double quote or backslash. Get and Delete pass the service and the account
// as process arguments other accounts can see, so neither may hold anything private, such as an email
// address: use an opaque name. When ctx ends during the call, the value may or may not have been stored.
func (s *Store) Set(ctx context.Context, service, account, value string) error {
	if err := s.check(service, account); err != nil {
		return wrap("set", service, err)
	}

	if len(value) > MaxValueLen {
		return wrap("set", service, fmt.Errorf("the value is longer than %d bytes", MaxValueLen))
	}

	line := s.setCommand(service, account, value)
	_, err := s.run(ctx, line, "-i")

	// Two first Sets of one item can both find none for -U to replace, and the later add then fails.
	// The item is there for a second run to replace.
	if exit, ok := errors.AsType[exitError](err); ok && exit == exitDuplicate {
		_, err = s.run(ctx, line, "-i")
	}

	return wrap("set", service, err)
}

// Get returns the value stored under service and account. The error wraps ErrNotFound when there is
// none. The service and the account are process arguments other accounts can see, so neither may hold
// anything private, such as an email address: use an opaque name.
func (s *Store) Get(ctx context.Context, service, account string) (string, error) {
	if err := s.check(service, account); err != nil {
		return "", wrap("get", service, err)
	}

	out, err := s.run(ctx, "", s.itemArgs("find-generic-password", service, account, "-w")...)
	if err != nil {
		return "", wrap("get", service, notFound(err))
	}

	value, err := decode(strings.TrimSuffix(out, "\n"))

	return value, wrap("get", service, err)
}

// Delete removes the value stored under service and account. The error wraps ErrNotFound when there
// is none. The service and the account are process arguments other accounts can see, so neither may
// hold anything private, such as an email address: use an opaque name.
func (s *Store) Delete(ctx context.Context, service, account string) error {
	if err := s.check(service, account); err != nil {
		return wrap("delete", service, err)
	}

	_, err := s.run(ctx, "", s.itemArgs("delete-generic-password", service, account)...)

	return wrap("delete", service, notFound(err))
}

func (s *Store) check(service, account string) error {
	if s.run == nil {
		return ErrUnsupported
	}

	if err := checkQuotable("service", service, MaxNameLen); err != nil {
		return err
	}

	return checkQuotable("account", account, MaxNameLen)
}

// setCommand returns the line that makes `security -i` store value. Every part that is not constant is
// base64 or has passed checkQuotable.
func (s *Store) setCommand(service, account, value string) string {
	line := `add-generic-password -U -s "` + service + `" -a "` + account + `" -w ` + encode(value)
	if s.file != "" {
		line += ` "` + s.file + `"`
	}

	return line + "\n"
}

// itemArgs returns the arguments that run command on the item of service and account.
func (s *Store) itemArgs(command, service, account string, flags ...string) []string {
	args := append([]string{command, "-s", service, "-a", account}, flags...)
	if s.file != "" {
		args = append(args, s.file)
	}

	return args
}

// checkQuotable refuses an s that is empty, longer than maxLen bytes, or not literal between double
// quotes on a line of `security -i`: a double quote ends the argument, a backslash escapes, a newline
// ends the command and a NUL the string.
func checkQuotable(what, s string, maxLen int) error {
	switch {
	case s == "":
		return fmt.Errorf("the %s is empty", what)
	case len(s) > maxLen:
		return fmt.Errorf("the %s is longer than %d bytes", what, maxLen)
	case strings.ContainsAny(s, `"\`) || strings.ContainsFunc(s, unicode.IsControl):
		return fmt.Errorf("the %s holds a control character, a double quote or a backslash", what)
	}

	return nil
}

func encode(value string) string {
	return valuePrefix + base64.StdEncoding.EncodeToString([]byte(value))
}

// decode reverses encode. Its error quotes nothing of stored.
func decode(stored string) (string, error) {
	encoded, ok := strings.CutPrefix(stored, valuePrefix)

	value, err := base64.StdEncoding.DecodeString(encoded)
	if !ok || err != nil {
		return "", errors.New("the stored value was not written by this package")
	}

	return string(value), nil
}

// notFound returns ErrNotFound for the exit status of a missing item, and any other err as it is.
func notFound(err error) error {
	if exit, ok := errors.AsType[exitError](err); ok && exit == exitNotFound {
		return ErrNotFound
	}

	return err
}

func wrap(op, service string, err error) error {
	if err == nil {
		return nil
	}

	return fmt.Errorf("keychain: %s %q: %w", op, service, err)
}
