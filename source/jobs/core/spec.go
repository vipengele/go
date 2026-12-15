package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Limits on the bounded fields of a spec.
const (
	maxNameBytes     = 200
	maxKeyBytes      = 200
	maxTagKeyBytes   = 100
	maxTagValueBytes = 200
	maxIdentBytes    = 100
)

// Limits on the size of a stored spec and of a recorded failure.
const (
	// MaxTags is the most Tags a JobSpec carries.
	MaxTags = 50
	// MaxTasks is the most Tasks a JobSpec carries.
	MaxTasks = 100
	// DefaultMaxPayloadBytes is the largest TaskSpec Payload the service accepts.
	DefaultMaxPayloadBytes = 256 << 10
	// MaxErrorBytes is the longest Attempt Error the service stores; a longer message is
	// truncated on a UTF-8 boundary.
	MaxErrorBytes = 4 << 10
	// MaxTimeout is the longest TaskSpec Timeout.
	MaxTimeout = 24 * time.Hour
	// MaxBackoff is the longest Backoff Initial or Max delay.
	MaxBackoff = 24 * time.Hour
)

// JobSpec is the immutable, anonymous definition of a Job.
type JobSpec struct {
	ID string
	// Name is the display name; at most 200 bytes and not unique.
	Name string
	// Key is the idempotency key; at most 200 bytes, empty for none.
	Key string
	// Tags are "key:value" pairs: a non-empty key of at most 100 bytes, a value of at most 200.
	Tags  []string
	Tasks []TaskSpec
}

// TaskSpec is the definition of one Task. A zero Timeout, MaxAttempts or Backoff field means the
// service default.
type TaskSpec struct {
	Name string
	// Namespace names the Namespace of the Job worker that runs the Task.
	Namespace string
	// Kind names the kind of work within the Namespace.
	Kind    string
	Payload json.RawMessage
	// Timeout is the Lease length; at most MaxTimeout.
	Timeout     time.Duration
	MaxAttempts int
	Backoff     Backoff
}

// Backoff is the delay between Attempts: Initial, multiplied by Factor after each, up to Max.
// Initial and Max are each at most MaxBackoff.
type Backoff struct {
	Initial time.Duration
	Factor  float64
	Max     time.Duration
}

// Namespace is a named set of Job workers and the address the service delivers to.
type Namespace struct {
	Name string
	// Address is an absolute http or https URL with a host and no userinfo. Validate checks
	// the URL's shape only: which hosts are reachable, and which Principal may replace an
	// existing Namespace's address, are decisions for the service and the Waker adapter.
	Address string
}

// Principal is the authenticated caller of a request.
type Principal struct {
	Subject string
}

// Validate checks the spec's bounds. It returns an error wrapping ErrInvalid.
func (s JobSpec) Validate() error {
	if len(s.Name) > maxNameBytes {
		return invalidf("name exceeds %d bytes", maxNameBytes)
	}
	if len(s.Key) > maxKeyBytes {
		return invalidf("key exceeds %d bytes", maxKeyBytes)
	}
	if len(s.Tags) > MaxTags {
		return invalidf("tags exceed %d", MaxTags)
	}
	for _, tag := range s.Tags {
		k, v, ok := strings.Cut(tag, ":")
		switch {
		case !ok || k == "":
			return invalidf("tag %q is not key:value with a non-empty key", tag)
		case len(k) > maxTagKeyBytes:
			return invalidf("tag key %q exceeds %d bytes", k, maxTagKeyBytes)
		case len(v) > maxTagValueBytes:
			return invalidf("tag value of %q exceeds %d bytes", k, maxTagValueBytes)
		}
	}
	if len(s.Tasks) == 0 {
		return invalidf("a job needs at least one task")
	}
	if len(s.Tasks) > MaxTasks {
		return invalidf("tasks exceed %d", MaxTasks)
	}
	for i, t := range s.Tasks {
		if err := t.Validate(); err != nil {
			var ie *invalidError
			if errors.As(err, &ie) {
				return invalidf("task %d: %s", i, ie.msg)
			}
			return fmt.Errorf("task %d: %w", i, err)
		}
	}
	return nil
}

// Validate checks the Task spec's bounds. Zero numeric fields are valid and mean the default.
func (t TaskSpec) Validate() error {
	if len(t.Name) > maxNameBytes {
		return invalidf("name exceeds %d bytes", maxNameBytes)
	}
	if !validIdent(t.Namespace) {
		return invalidf("namespace %q does not match [A-Za-z0-9._-]{1,%d}", t.Namespace, maxIdentBytes)
	}
	if !validIdent(t.Kind) {
		return invalidf("kind %q does not match [A-Za-z0-9._-]{1,%d}", t.Kind, maxIdentBytes)
	}
	if len(t.Payload) > DefaultMaxPayloadBytes {
		return invalidf("payload of %d bytes exceeds %d", len(t.Payload), DefaultMaxPayloadBytes)
	}
	if len(t.Payload) > 0 && !json.Valid(t.Payload) {
		return invalidf("payload is not valid JSON")
	}
	if t.Timeout < 0 || t.MaxAttempts < 0 {
		return invalidf("timeout and max attempts must not be negative")
	}
	if t.Timeout > MaxTimeout {
		return invalidf("timeout exceeds %s", MaxTimeout)
	}
	if t.Backoff.Initial > MaxBackoff || t.Backoff.Max > MaxBackoff {
		return invalidf("backoff delays exceed %s", MaxBackoff)
	}
	if b := t.Backoff; b.Initial < 0 || b.Max < 0 || !(b.Factor >= 0) {
		return invalidf("backoff must not be negative")
	}
	return nil
}

// Validate checks the Namespace's name and that its address is an absolute http or https URL
// with a host and no userinfo.
func (n Namespace) Validate() error {
	if !validIdent(n.Name) {
		return invalidf("namespace %q does not match [A-Za-z0-9._-]{1,%d}", n.Name, maxIdentBytes)
	}
	if n.Address == "" {
		return invalidf("namespace %q has no address", n.Name)
	}
	u, err := url.Parse(n.Address)
	if err != nil {
		return invalidf("namespace %q address is not a valid URL", n.Name)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return invalidf("namespace %q address scheme must be http or https", n.Name)
	}
	if u.Hostname() == "" {
		return invalidf("namespace %q address has no host", n.Name)
	}
	if u.User != nil {
		return invalidf("namespace %q address must not carry userinfo", n.Name)
	}
	return nil
}

// invalidError is the refusal of a spec, carrying the message core built. NewProblem returns its
// text to the client; the rest of a chain that wraps ErrInvalid never reaches it.
type invalidError struct{ msg string }

func (e *invalidError) Error() string { return ErrInvalid.Error() + ": " + e.msg }

func (e *invalidError) Unwrap() error { return ErrInvalid }

func invalidf(format string, args ...any) error {
	return &invalidError{msg: fmt.Sprintf(format, args...)}
}

// validIdent reports whether s matches [A-Za-z0-9._-]{1,100}.
func validIdent(s string) bool {
	if s == "" || len(s) > maxIdentBytes {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}
