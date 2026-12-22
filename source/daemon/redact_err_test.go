package daemon

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestRedactURLsStripsURLCredentialsFromTheText(t *testing.T) {
	dial := errors.New("dial tcp 10.0.0.1:443: connection refused")
	urlErr := func(raw string) error { return &url.Error{Op: "Get", URL: raw, Err: dial} }
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "query token",
			err:  urlErr("https://h/p?access_token=s3cret&b=2&flag"),
			want: `Get "https://h/p?access_token=REDACTED&b=REDACTED&flag": ` + dial.Error(),
		},
		{
			name: "userinfo password and fragment",
			err:  urlErr("https://me:s3cret@h/p#access_token=s3cret"),
			want: `Get "https://me:REDACTED@h/p": ` + dial.Error(),
		},
		{
			name: "userinfo without password",
			err:  urlErr("https://me@h/p"),
			want: `Get "https://me@h/p": ` + dial.Error(),
		},
		{
			name: "nested wrap",
			err:  fmt.Errorf("daemon: runner %q: %w", "a", urlErr("https://h/p?token=s3cret")),
			want: `daemon: runner "a": Get "https://h/p?token=REDACTED": ` + dial.Error(),
		},
		{
			name: "joined branches",
			err:  errors.Join(errors.New("first"), urlErr("https://h/a?k=s3cret"), urlErr("https://h/b?k=s3cret")),
			want: "first\n" + `Get "https://h/a?k=REDACTED": ` + dial.Error() + "\n" + `Get "https://h/b?k=REDACTED": ` + dial.Error(),
		},
		{
			name: "quoted form of a URL holding a quote",
			err:  urlErr(`https://h/p?k="s3cret"`),
			want: `Get "https://h/p?k=REDACTED": ` + dial.Error(),
		},
		{
			name: "unparseable URL drops its query and userinfo",
			err:  urlErr("https://me:s3cret@[::1/p?access_token=s3cret#f"),
			want: `Get "https://[::1/p": ` + dial.Error(),
		},
		{
			name: "unparseable URL with an empty userinfo drops the at sign",
			err:  urlErr("https://@[::1/p?access_token=s3cret"),
			want: `Get "https://[::1/p": ` + dial.Error(),
		},
		{
			name: "unparseable URL without a scheme drops its query",
			err:  urlErr("%zz/p?access_token=s3cret#f"),
			want: `Get "%zz/p": ` + dial.Error(),
		},
		{
			name: "unparseable URL without a scheme drops its fragment",
			err:  urlErr("%zz/p#access_token=s3cret"),
			want: `Get "%zz/p": ` + dial.Error(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := redactURLs(tt.err)
			if got.Error() != tt.want {
				t.Errorf("redactURLs = %q, want %q", got.Error(), tt.want)
			}
			if strings.Contains(got.Error(), "s3cret") {
				t.Errorf("redactURLs = %q, still holds the credential", got.Error())
			}
			if !errors.Is(got, tt.err) || !errors.Is(got, dial) {
				t.Errorf("redactURLs = %v, want it to wrap %v and %v", got, tt.err, dial)
			}
		})
	}
}

func TestRedactURLsReturnsAnErrorWithoutAURLAsItIs(t *testing.T) {
	plain := fmt.Errorf("wrapped: %w", errors.New("boom"))
	if got := redactURLs(plain); got != plain {
		t.Errorf("redactURLs = %#v, want the error itself", got)
	}
	empty := &url.Error{Op: "Get", URL: "", Err: errors.New("boom")}
	if got := redactURLs(empty); got != error(empty) {
		t.Errorf("redactURLs = %#v, want a *url.Error with no URL as it is", got)
	}
	if got := redactURLs(nil); got != nil {
		t.Errorf("redactURLs(nil) = %v, want nil", got)
	}
}

func TestRunLogsARunnerErrorWithoutItsURLCredentials(t *testing.T) {
	logs, logger := newCapture()
	urlErr := &url.Error{Op: "Get", URL: "https://h/p?access_token=s3cret", Err: errors.New("dial tcp: refused")}
	a, b := newScripted("a"), newScripted("b")
	b.startErr = urlErr
	h := launchRun(t, []Option{WithLogger(logger)}, a, b)
	if err := <-h.result; !errors.Is(err, urlErr) {
		t.Errorf("Run = %v, want it to wrap %v", err, urlErr)
	}
	var failed *logged
	for _, r := range logs.all() {
		if r.msg == msgStartFailed {
			failed = &r
		}
	}
	if failed == nil {
		t.Fatalf("no %q record in %v", msgStartFailed, logs.all())
	}
	text := failed.attrs["err"].String()
	if strings.Contains(text, "s3cret") || !strings.Contains(text, "access_token=REDACTED") {
		t.Errorf("err = %q, want the token's value stripped", text)
	}
	if !errors.Is(errAttr(failed.attrs["err"]), urlErr) {
		t.Errorf("err = %v, want it to wrap %v", text, urlErr)
	}
	h.finish()
}
