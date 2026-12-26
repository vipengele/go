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
	line := func(shown string) string { return `Get "` + shown + `": ` + dial.Error() }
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
			err:  fmt.Errorf("daemon: member %q: %w", "a", urlErr("https://h/p?token=s3cret")),
			want: `daemon: member "a": Get "https://h/p?token=REDACTED": ` + dial.Error(),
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
			name: "a URL that is a prefix of a later one",
			err:  errors.Join(urlErr("https://h/leave?node=a"), urlErr("https://h/leave?node=a&access_token=s3cret")),
			want: line("https://h/leave?node=REDACTED") + "\n" + line("https://h/leave?node=REDACTED&access_token=REDACTED"),
		},
		{
			name: "a URL that is a prefix of an earlier one",
			err:  errors.Join(urlErr("https://h/leave?node=a&access_token=s3cret"), urlErr("https://h/leave?node=a")),
			want: line("https://h/leave?node=REDACTED&access_token=REDACTED") + "\n" + line("https://h/leave?node=REDACTED"),
		},
		{
			name: "a URL with userinfo that is a prefix of another",
			err:  errors.Join(urlErr("https://u:pw@h/v1"), urlErr("https://u:pw@h/v1/x?token=s3cret")),
			want: line("https://u:REDACTED@h/v1") + "\n" + line("https://u:REDACTED@h/v1/x?token=REDACTED"),
		},
		{
			name: "a URL holding a quote that is a prefix of another, named both quoted and raw",
			err: errors.Join(urlErr(`https://h/p?k="a"`),
				fmt.Errorf(`sent %s: %w`, `https://h/p?k="a"&access_token=s3cret`, urlErr(`https://h/p?k="a"&access_token=s3cret`))),
			want: line("https://h/p?k=REDACTED") + "\n" + "sent https://h/p?k=REDACTED&access_token=REDACTED: " +
				line("https://h/p?k=REDACTED&access_token=REDACTED"),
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
