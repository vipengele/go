package urlredact

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestErrorStripsURLCredentialsFromTheText(t *testing.T) {
	dial := errors.New("dial tcp 10.0.0.1:443: connection refused")
	urlErr := func(raw string) error { return &url.Error{Op: "Get", URL: raw, Err: dial} }
	line := func(shown string) string { return `Get "` + shown + `": ` + dial.Error() }
	quoted := func(raw string) error { return fmt.Errorf("in %q: %w", raw, dial) }
	inQuotes := func(shown string) string { return `in "` + shown + `": ` + dial.Error() }
	bare := func(raw string) error { return fmt.Errorf("update: GET %s: %w", raw, dial) }
	inBare := func(shown string) string { return "update: GET " + shown + ": " + dial.Error() }
	_, portErr := url.Parse("https://u:s3cret/x@h/p") //nolint:staticcheck // its parse error is a case below
	tests := []struct {
		name string
		err  error
		want string
	}{
		// The URL of a *url.Error.
		{"query token", urlErr("https://h/p?access_token=s3cret&b=2&flag"), line("https://h/p")},
		{"bare query token", urlErr("https://h/p?s3cret"), line("https://h/p")},
		{"userinfo password and fragment", urlErr("https://me:s3cret@h/p#access_token=s3cret"), line("https://h/p")},
		{"username-only token", urlErr("https://s3cret@h/p"), line("https://h/p")},
		{"port and escaped path", urlErr("https://h:8443/a%20b?s3cret"), line("https://h:8443/a%20b")},
		{"nested wrap", fmt.Errorf("daemon: member %q: %w", "a", urlErr("https://h/p?token=s3cret")), `daemon: member "a": ` + line("https://h/p")},
		{
			"joined branches",
			errors.Join(errors.New("first"), urlErr("https://h/a?k=s3cret"), urlErr("https://h/b?k=s3cret")),
			"first\n" + line("https://h/a") + "\n" + line("https://h/b"),
		},
		{"quoted form of a URL holding a quote", urlErr(`https://h/p?k="s3cret"`), line("https://h/p")},
		{"query holding a space", urlErr("https://h/p?k=a s3cret"), line("https://h/p")},
		{"unparseable URL with userinfo", urlErr("https://me:s3cret@[::1/p?access_token=s3cret#f"), line("https://[::1/p")},
		{"unparseable URL with an empty userinfo", urlErr("https://@[::1/p?access_token=s3cret"), line("https://[::1/p")},
		{"unparseable URL without a scheme, query", urlErr("%zz/p?access_token=s3cret#f"), line("%zz/p")},
		{"unparseable URL without a scheme, fragment", urlErr("%zz/p#access_token=s3cret"), line("%zz/p")},

		// One URL that starts another.
		{
			"prefix of a later URL",
			errors.Join(urlErr("https://h/leave?node=a"), urlErr("https://h/leave?node=a&access_token=s3cret")),
			line("https://h/leave") + "\n" + line("https://h/leave"),
		},
		{
			"prefix of an earlier URL",
			errors.Join(urlErr("https://h/leave?node=a&access_token=s3cret"), urlErr("https://h/leave?node=a")),
			line("https://h/leave") + "\n" + line("https://h/leave"),
		},
		{
			"prefix with userinfo",
			errors.Join(urlErr("https://u:s3cret@h/v1"), urlErr("https://u:s3cret@h/v1/x?token=s3cret")),
			line("https://h/v1") + "\n" + line("https://h/v1/x"),
		},
		{
			"prefix holding a quote, named both quoted and raw",
			errors.Join(urlErr(`https://h/p?k="a"`),
				fmt.Errorf(`sent %s: %w`, `https://h/p?k="a"&access_token=s3cret`, urlErr(`https://h/p?k="a"&access_token=s3cret`))),
			line("https://h/p") + "\nsent https://h/p: " + line("https://h/p"),
		},

		// A URL another error type prints as it is.
		{"unquoted query", bare("https://h/p?token=s3cret"), inBare("https://h/p")},
		{"unquoted userinfo", bare("https://u:s3cret@h/p"), inBare("https://h/p")},
		{"unquoted URL in brackets", errors.New("no answer (https://h/p?token=s3cret), giving up"), "no answer (https://h/p), giving up"},
		{"unquoted URL after a key", errors.New("dsn=postgres://u:s3cret@h/db is down"), "dsn=postgres://h/db is down"},
		{"unquoted URL in the query of a path", bare("/cb?token=s3cret&next=https://h/p"), inBare("/cb")},
		{"several unquoted URLs", errors.New("https://h/a?s3cret then https://s3cret@h/b"), "https://h/a then https://h/b"},
		{"unquoted URLs joined by a comma", errors.New("tried https://h/a,https://u:s3cret@h/b"), "tried [URL redacted]"},
		{
			"masked password beside the raw URL",
			fmt.Errorf("update: GET %s: timed out: %w", "https://u:s3cret@h/x?token=s3cret", urlErr("https://u:***@h/x?token=s3cret")),
			"update: GET https://h/x: timed out: " + line("https://h/x"),
		},

		// A userinfo holding a reserved character ends in an @ past what reads as the host.
		{"password holding a slash", bare("https://u:s3cret/x@h/p"), inBare("[URL redacted]")},
		{"password holding a question mark", bare("https://u:s3cret?x@h/p"), inBare("[URL redacted]")},
		{"password holding a hash", bare("https://u:s3cret#x@h/p"), inBare("[URL redacted]")},
		{"password holding an at sign", bare("https://u:s3cret@s3cret@h/p"), inBare("https://h/p")},
		{"username holding a slash", urlErr("https://s3cret/x@h/p"), line("[URL redacted]")},
		{"masked username holding a slash", urlErr("https://s3cret/x:***@h/p"), line("[URL redacted]")},
		{"masked username holding a question mark", urlErr("https://s3cret?x:***@h/p"), line("[URL redacted]")},
		{"masked username holding an at sign", urlErr("https://s3cret@x:***@h/p"), line("https://h/p")},
		{
			"password the parse error quotes as a port",
			portErr,
			`parse "[URL redacted]": invalid port [redacted] after host`,
		},

		// A quoted string that is not a URL alone.
		{
			"relative Location",
			errors.New(`failed to parse Location header "/x%zz?sig=s3cret": parse "/x%zz?sig=s3cret": invalid URL escape "%zz"`),
			`failed to parse Location header "/x%zz": parse "/x%zz": invalid URL escape "%zz"`,
		},
		{"relative URL with a fragment", quoted("/x y#access_token=s3cret"), inQuotes("/x y")},
		{"relative URL holding quotes", quoted(`/x"y%zz?k="s3cret"`), inQuotes(`/x\"y%zz`)},
		{"relative URL whose query holds a URL", quoted("/cb?token=s3cret&next=https://h/p"), inQuotes("/cb")},
		{"scheme-relative URL", quoted("//u:s3cret@h/%zz"), inQuotes("//h/%zz")},
		{"URL without a scheme name", quoted("://u:s3cret@h/p"), inQuotes("://h/p")},
		{"text before the URL", quoted("Location: https://u:s3cret@h/p?sig=a s3cret"), inQuotes("Location: https://h/p")},
		{"several quoted URLs", fmt.Errorf("%q", []string{"https://h/a?s3cret", "https://s3cret@h/b"}), `["https://h/a" "https://h/b"]`},
		{"several URLs in one quoted string", quoted("https://h/a or https://u:s3cret@h/b"), inQuotes("[URL redacted]")},
		{
			"quoted error text that quotes its URLs",
			quoted(`Get "https://h/p?k=\"a\" s3cret": then "https://h/b?s3cret"`),
			inQuotes(`Get \"https://h/p`),
		},
		{
			"quoted error text that quotes a header line",
			quoted(`malformed MIME header line: "Set-Cookie: id=s3cret"`),
			inQuotes("malformed MIME header line: [redacted]"),
		},
		{
			"JSON body",
			errors.New(`status 403: {"url":"https://h/p?sig=s3cret","ok":false}`),
			`status 403: {"url":"https://h/p","ok":false}`,
		},
		{
			"an unpaired quote on an earlier line",
			errors.Join(errors.New(`body {"a`), urlErr("https://h/p?k=a s3cret")),
			"body {\"a\n" + line("https://h/p"),
		},

		// Text a server sent, which net/http and its HTTP/2 transport quote.
		{"header line", errors.New(`malformed MIME header line: "Set-Cookie: id=s3cret\x01"`), "malformed MIME header line: [redacted]"},
		{"first header line", errors.New(`malformed MIME header initial line: " id=s3cret"`), "malformed MIME header initial line: [redacted]"},
		{"header line without a colon", errors.New(`malformed MIME header: missing colon: "s3cret"`), "malformed MIME header: missing colon: [redacted]"},
		{"status line", errors.New(`malformed HTTP response "Set-Cookie: id=\"s3cret\""`), "malformed HTTP response [redacted]"},
		{"status code", errors.New(`malformed HTTP status code "s3cret"`), "malformed HTTP status code [redacted]"},
		{"HTTP version", errors.New(`malformed HTTP version "s3cret"`), "malformed HTTP version [redacted]"},
		{"Content-Length", errors.New(`bad Content-Length "s3cret"`), "bad Content-Length [redacted]"},
		{
			"several Content-Lengths",
			errors.New(`http: message cannot contain multiple Content-Length headers; got ["1" "s3cret"]`),
			"http: message cannot contain multiple Content-Length headers; got [redacted]",
		},
		{"transfer encoding", errors.New(`unsupported transfer encoding: "s3cret"`), "unsupported transfer encoding: [redacted]"},
		{"trailer", errors.New(`bad trailer key "s3cret"`), "bad trailer key [redacted]"},
		{"HTTP/2 field name", errors.New(`invalid header field name "s3cret"`), "invalid header field name [redacted]"},
		{"HTTP/2 pseudo-header", errors.New(`invalid pseudo-header ":s3cret"`), "invalid pseudo-header [redacted]"},
		{
			"GOAWAY",
			errors.New(`http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=NO_ERROR, debug="s3cret"`),
			"http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=NO_ERROR, debug=[redacted]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Error(tt.err)
			if got.Error() != tt.want {
				t.Errorf("Error = %s\nwant    %s", got, tt.want)
			}
			if strings.Contains(got.Error(), "s3cret") {
				t.Errorf("Error = %q, still holds the credential", got)
			}
			if !errors.Is(got, tt.err) {
				t.Errorf("Error = %v, want it to wrap %v", got, tt.err)
			}
		})
	}
}

func TestErrorKeepsTheChain(t *testing.T) {
	cause := &url.Error{Op: "Get", URL: "https://h/p?token=s3cret", Err: io.ErrUnexpectedEOF}
	got := Error(fmt.Errorf("download: %w", cause))
	var urlErr *url.Error
	if !errors.Is(got, io.ErrUnexpectedEOF) || !errors.As(got, &urlErr) || urlErr != cause {
		t.Errorf("Error = %#v, want one wrapping %#v", got, cause)
	}
}

func TestErrorReturnsAnErrorItLeavesUnchangedAsItIs(t *testing.T) {
	if got := Error(nil); got != nil {
		t.Errorf("Error(nil) = %v, want nil", got)
	}
	for _, err := range []error{
		fmt.Errorf("wrapped: %w", errors.New("boom")),
		&url.Error{Op: "Get", URL: "", Err: errors.New("boom")},
		&url.Error{Op: "Get", URL: "https://h:1/a%20b", Err: errors.New("boom")},
		errors.New("GET https://h/p: status 500; see file:///tmp/log."),
		errors.New(`member "worker #2" failed: is it up?`),
		errors.New(`open "C:\dir": 5" disk // "a\tb" me@example`),
	} {
		if got := Error(err); got != err {
			t.Errorf("Error = %#v, want the error itself: %v", got, err)
		}
	}
}

// The errors net/http gives for a response it cannot read quote what the server sent, so they are
// taken from a real client.
func TestErrorStripsServerTextFromARealClientsError(t *testing.T) {
	tests := []struct {
		name, response, want string
	}{
		{"relative Location", "HTTP/1.1 302 Found\r\nLocation: /x%zz?sig=s3cret\r\n\r\n", `Location header "/x%zz"`},
		{"absolute Location", "HTTP/1.1 302 Found\r\nLocation: https://u:s3cret@cdn.example/%zz?sig=s3cret\r\n\r\n", `Location header "https://cdn.example/%zz"`},
		{"header line", "HTTP/1.1 200 OK\r\nSet-Cookie: id=s3cret\x01\r\n\r\n", "malformed MIME header line: [redacted]"},
		{"header line without a colon", "HTTP/1.1 200 OK\r\ns3cret\r\n\r\n", "malformed MIME header: missing colon: [redacted]"},
		{"status line", "Set-Cookie: id=s3cret\r\n\r\n", "malformed HTTP "},
		{"Content-Length", "HTTP/1.1 200 OK\r\nContent-Length: s3cret\r\n\r\n", "bad Content-Length [redacted]"},
		{"transfer encoding", "HTTP/1.1 200 OK\r\nTransfer-Encoding: s3cret\r\n\r\n", "unsupported transfer encoding: [redacted]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Errorf("Hijack: %v", err)
					return
				}
				defer func(c net.Conn) { _ = c.Close() }(conn)
				_, _ = io.WriteString(conn, tt.response)
			}))
			defer srv.Close()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/start?token=s3cret", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := srv.Client().Do(req)
			if err == nil {
				_ = resp.Body.Close()
				t.Fatal("Do succeeded, want an error")
			}
			if !strings.Contains(err.Error(), "s3cret") {
				t.Fatalf("Do = %v, want an error that holds the credential", err)
			}
			got := Error(err).Error()
			if strings.Contains(got, "s3cret") || !strings.Contains(got, tt.want) || !strings.Contains(got, `Get "`+srv.URL+`/start"`) {
				t.Errorf("Error = %s\nwant the request's URL stripped and %s", got, tt.want)
			}
		})
	}
}
