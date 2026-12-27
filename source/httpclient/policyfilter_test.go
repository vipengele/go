package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"go.vipengele.org/resilience"
)

func TestFailedStatus(t *testing.T) {
	t.Parallel()

	for code, want := range map[int]bool{
		500: true, 503: true, 599: true, 408: true, 429: true,
		200: false, 301: false, 400: false, 404: false, 600: false,
	} {
		if got := failedStatus(code); got != want {
			t.Errorf("failedStatus(%d) = %t; want %t", code, got, want)
		}
	}
}

func TestWithContextErrorReturnsAnyOtherErrorUnchanged(t *testing.T) {
	t.Parallel()

	userLeft := errors.New("user left")

	plain, cancel := context.WithCancel(t.Context())
	cancel()

	caused, cancelCause := context.WithCancelCause(t.Context())
	cancelCause(userLeft)

	refusal := resilience.NewRefusal("api", resilience.ReasonTimeout)

	attemptEnded, endAttempt := context.WithCancelCause(t.Context())
	endAttempt(&attemptEnd{cause: refusal})

	for name, tc := range map[string]struct {
		ctx context.Context
		err error
	}{
		"ended by the retry policy":   {attemptEnded, context.Cause(attemptEnded)},
		"live context":                {t.Context(), userLeft},
		"cancelled without a cause":   {plain, context.Canceled},
		"unrelated to the cause":      {caused, errors.New("reset")},
		"already the context's error": {caused, context.Canceled},
	} {
		if got := withContextError(tc.ctx, tc.err); got != tc.err {
			t.Errorf("%s: withContextError = %v; want %v itself", name, got, tc.err)
		}
	}
}

func TestWithContextErrorIgnoresAnAttemptEndInsideAnotherCause(t *testing.T) {
	t.Parallel()

	sibling := fmt.Errorf("sibling: %w", &attemptEnd{cause: errors.New("timed out")})

	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(sibling)

	if got := withContextError(ctx, sibling); !errors.Is(got, context.Canceled) || !errors.Is(got, sibling) {
		t.Errorf("withContextError = %v; want one matching context.Canceled and %v", got, sibling)
	}
}

func TestFilterNameQualifiesThePolicyNameByKind(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ policy, kind, want string }{
		{"payments", "retry", "payments/retry"},
		{"payments/retry", "retry", "payments/retry"},
		{"payments/timeout", "retry", "payments/timeout/retry"},
		{"payments-retry", "retry", "payments-retry/retry"},
		{"payments/circuit-breaker", "circuit-breaker", "payments/circuit-breaker"},
	} {
		if got := filterName(tc.policy, tc.kind); got != tc.want {
			t.Errorf("filterName(%q, %q) = %q; want %q", tc.policy, tc.kind, got, tc.want)
		}
	}
}

func TestPolicyAccessors(t *testing.T) {
	t.Parallel()

	if _, ok := Attempts(nil); ok {
		t.Error("Attempts(nil) reported a value")
	}

	if _, ok := CircuitState(nil); ok {
		t.Error("CircuitState(nil) reported a value")
	}

	if idempotent(nil) {
		t.Error("idempotent(nil) = true")
	}

	setAttempts(nil, 1)
	setCircuitState(nil, resilience.StateOpen)

	a := &Attributes{}
	setAttempts(a, 3)
	setCircuitState(a, resilience.StateOpen)
	Idempotent().Set(a, true)

	if n, ok := Attempts(a); !ok || n != 3 {
		t.Errorf("Attempts = %d, %t; want 3, true", n, ok)
	}

	if s, ok := CircuitState(a); !ok || s != resilience.StateOpen {
		t.Errorf("CircuitState = %q, %t; want open, true", s, ok)
	}

	if !idempotent(a) {
		t.Error("idempotent = false after Set")
	}
}

type closeErrBody struct {
	io.Reader
	err   error
	calls int
}

func (b *closeErrBody) Close() error {
	b.calls++

	return b.err
}

func TestOnCloseRunsOnce(t *testing.T) {
	t.Parallel()

	boom := errors.New("close")
	body := &closeErrBody{Reader: strings.NewReader("x"), err: boom}
	ran := 0
	wrapped := onClose(body, func() { ran++ })

	if err := wrapped.Close(); !errors.Is(err, boom) {
		t.Errorf("Close = %v; want the body's error", err)
	}

	if ran != 1 || body.calls != 1 {
		t.Errorf("after first Close: ran %d, closed %d; want 1, 1", ran, body.calls)
	}

	_ = wrapped.Close()

	if ran != 1 {
		t.Errorf("fn ran %d times; want 1", ran)
	}
}

func TestAttemptRequest(t *testing.T) {
	t.Parallel()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://example.test/", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}

	first, err := attemptRequest(req.Context(), req, 1)
	if err != nil || first.Body != req.Body || Attempt(first.Context()) != 1 {
		t.Errorf("first attempt: err %v, body kept %t, attempt %d", err, first.Body == req.Body, Attempt(first.Context()))
	}

	second, err := attemptRequest(req.Context(), req, 2)
	if err != nil {
		t.Fatal(err)
	}

	got, _ := io.ReadAll(second.Body)
	if string(got) != "payload" || second.Body == req.Body || Attempt(second.Context()) != 2 {
		t.Errorf("second attempt: body %q, attempt %d", got, Attempt(second.Context()))
	}

	if Attempt(req.Context()) != 1 || req.Context() == second.Context() {
		t.Error("the original request changed")
	}

	boom := errors.New("getbody")
	req.GetBody = func() (io.ReadCloser, error) { return nil, boom }

	if _, err := attemptRequest(req.Context(), req, 2); !errors.Is(err, boom) {
		t.Errorf("err = %v; want GetBody's error", err)
	}
}

func TestDiscardClosesTheBodyUnread(t *testing.T) {
	t.Parallel()

	discard(nil)
	discard(&http.Response{})

	content := strings.NewReader("busy")
	body := &closeErrBody{Reader: content}
	discard(&http.Response{Body: body})

	if body.calls != 1 || content.Len() != 4 {
		t.Errorf("closed %d times with %d bytes unread; want 1 with 4", body.calls, content.Len())
	}
}

// writeSideBody is a body with a Write method, which records what is written.
type writeSideBody struct {
	io.Reader

	written strings.Builder
}

func (b *writeSideBody) Write(p []byte) (int, error) { return b.written.Write(p) }

func (*writeSideBody) Close() error { return nil }

// halfCloseSideBody is a writeSideBody that also half-closes.
type halfCloseSideBody struct {
	writeSideBody

	halfClosed int
}

func (b *halfCloseSideBody) CloseWrite() error {
	b.halfClosed++

	return nil
}

func TestOnCloseKeepsTheWriteSideOfTheBody(t *testing.T) {
	t.Parallel()

	t.Run("write only", func(t *testing.T) {
		t.Parallel()

		body := &writeSideBody{Reader: strings.NewReader("x")}
		wrapped := onClose(body, func() {})

		w, ok := wrapped.(io.Writer)
		if !ok {
			t.Fatal("the wrapper lost Write")
		}

		if _, ok := wrapped.(closeWriter); ok {
			t.Error("the wrapper gained CloseWrite the body lacks")
		}

		if n, err := w.Write([]byte("hi")); err != nil || n != 2 || body.written.String() != "hi" {
			t.Errorf("Write = %d, %v, wrote %q; want 2, nil, hi", n, err, body.written.String())
		}
	})

	t.Run("write and half-close", func(t *testing.T) {
		t.Parallel()

		body := &halfCloseSideBody{writeSideBody: writeSideBody{Reader: strings.NewReader("x")}}
		wrapped := onClose(body, func() {})

		cw, ok := wrapped.(closeWriter)
		if !ok {
			t.Fatal("the wrapper lost CloseWrite")
		}

		if err := cw.CloseWrite(); err != nil || body.halfClosed != 1 {
			t.Errorf("CloseWrite = %v, half-closed %d times; want nil, 1", err, body.halfClosed)
		}
	})
}
