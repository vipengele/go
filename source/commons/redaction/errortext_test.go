package redaction

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// partialError is an error whose message may leave out some of the errors it wraps.
type partialError struct {
	message string
	causes  []error
}

func (e *partialError) Error() string   { return e.message }
func (e *partialError) Unwrap() []error { return e.causes }

func TestErrorStripsURLCredentialsFromTheText(t *testing.T) {
	const flat = "*errors.errorString [redacted]"
	dial := errors.New("dial tcp 10.0.0.1:443: connection refused")
	get := func(raw string, cause error) error { return &url.Error{Op: "Get", URL: raw, Err: cause} }
	urlErr := func(raw string) error { return get(raw, dial) }
	line := func(shown string) string { return `Get "` + shown + `": ` + dial.Error() }
	server := func(text string) error { return get("https://h/p", errors.New(text)) }
	fromServer := func(shown string) string { return `Get "https://h/p": ` + shown }
	_, portErr := url.Parse("https://u:s3cret/x@h/p") //nolint:staticcheck // its parse error is a case below
	tests := []struct {
		name string
		err  error
		want string
	}{
		// The URL of a *url.Error keeps what is before its query or fragment, and nothing with an @.
		{"query token", urlErr("https://h/p?access_token=s3cret&b=2&flag"), line("https://h/p[redacted]")},
		{"bare query token", urlErr("https://h/p?s3cret"), line("https://h/p[redacted]")},
		{"port and escaped path", urlErr("https://h:8443/a%20b?s3cret"), line("https://h:8443/a%20b[redacted]")},
		{"query holding a quote", urlErr(`https://h/p?k="s3cret"`), line("https://h/p[redacted]")},
		{"query holding a colon and a space", urlErr("https://h/p?k=a: s3cret"), line("https://h/p[redacted]")},
		{"no scheme, query", urlErr("%zz/p?access_token=s3cret#f"), line("%zz/p[redacted]")},
		{"no slash, query after a space", urlErr("cb%zz? token=s3cret"), line("cb%zz[redacted]")},
		{"no scheme, fragment after a space", urlErr("/cb%zz #access_token=s3cret"), line("/cb%zz [redacted]")},
		{"userinfo password and fragment", urlErr("https://me:s3cret@h/p#access_token=s3cret"), line("[redacted]")},
		{"username-only token", urlErr("https://s3cret@h/p"), line("[redacted]")},
		{"userinfo of an unparseable URL", urlErr("https://me:s3cret@[::1/p?access_token=s3cret#f"), line("[redacted]")},
		{"masked username holding a question mark", urlErr("https://s3cret?x:***@h/p"), line("[redacted]")},
		{"userinfo, scheme-less, with a space", urlErr("user_name:a s3cret@proxy:3128"), line("[redacted]")},
		{
			"username holding a slash, which the dial error names as the host",
			get("https://s3cret/x@h/p", &net.DNSError{Err: "no such host", Name: "s3cret"}),
			`Get "[redacted]": [redacted]`,
		},
		{"password the parse error quotes as a port", portErr, `parse "[redacted]": invalid port [redacted]`},

		// Each error of a chain is judged alone.
		{"nested wrap", fmt.Errorf("daemon: member %q: %w", "a", urlErr("https://h/p?token=s3cret")), `daemon: member "a": ` + line("https://h/p[redacted]")},
		{
			"joined, one URL the prefix of the other",
			errors.Join(errors.New("first"), urlErr("https://h/leave?node=a"), urlErr("https://h/leave?node=a&access_token=s3cret")),
			"first\n" + line("https://h/leave[redacted]") + "\n" + line("https://h/leave[redacted]"),
		},
		{
			"joined, the longer URL first",
			errors.Join(urlErr("https://u:s3cret@h/v1/x?token=s3cret"), urlErr("https://u:s3cret@h/v1")),
			line("[redacted]") + "\n" + line("[redacted]"),
		},
		{"message with a URL", fmt.Errorf("update: GET %s: %w", "https://h/p?token=s3cret", dial), "[redacted]: " + dial.Error()},
		{
			"message with a URL around a *url.Error",
			fmt.Errorf("update: GET %s: timed out: %w", "https://u:s3cret@h/x?token=s3cret", urlErr("https://u:***@h/x?token=s3cret")),
			"[redacted]: " + line("[redacted]"),
		},
		{"message with a URL that holds separators", fmt.Errorf("GET %s: %w", "https://u:s3cret\n: x@h/p", dial), "[redacted]: " + dial.Error()},
		{"message with a URL around two causes", fmt.Errorf("%w: /p?s3cret: %w", dial, io.EOF), "[redacted]: " + dial.Error() + ": EOF"},
		{
			"message with a URL that leaves out one of its causes",
			&partialError{"GET https://h/p?s3cret: EOF", []error{dial, io.EOF}},
			"[redacted]: EOF",
		},
		{"message after the cause", fmt.Errorf("(%w) at /p", urlErr("https://h/p?s3cret")), "(" + line("https://h/p[redacted]") + ") at /p"},

		// A message with no cause is withheld whole.
		{"URL and text", errors.New("no answer (https://h/p?token=s3cret), giving up"), flat},
		{"JSON with escaped slashes", errors.New(`got {"url":"https:\/\/u:s3cret@h\/p"}`), flat},
		{
			"plain body of a StatusError",
			errors.New("update: GET https://h/p?token=s3cret: unexpected status 404: Cannot GET /p?token=s3cret"),
			flat + ": unexpected status 404",
		},
		{
			"body of several lines that holds no URL",
			errors.New("update: GET https://h/p: unexpected status 500: oops\n\nid: s3cret\n"),
			flat + ": unexpected status 500",
		},

		// Text a server sent, which net/http and its HTTP/2 transport quote.
		{"relative Location", server(`failed to parse Location header "/x%zz?sig=s3cret": parse "/x%zz?sig=s3cret": invalid URL escape "%zz"`), fromServer(flat)},
		{"header line", server(`malformed MIME header line: "Set-Cookie: id=s3cret\x01"`), fromServer("malformed MIME header line: [redacted]")},
		{"status line", server(`malformed HTTP response "Set-Cookie: id=\"s3cret\""`), fromServer("malformed HTTP response [redacted]")},
		{
			"several Content-Lengths",
			server(`http: message cannot contain multiple Content-Length headers; got ["1" "s3cret"]`),
			fromServer("http: message cannot contain multiple Content-Length headers; got [[redacted]"),
		},
		{
			"GOAWAY",
			server(`http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=NO_ERROR, debug="s3cret"`),
			fromServer("http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=NO_ERROR, debug=[redacted]"),
		},
		{
			"trailer line of a body, below a message with a URL",
			fmt.Errorf("update: GET https://h/p: %w", errors.New(`malformed line: "s3cret"`)),
			"update: GET https://h/p: malformed line: [redacted]",
		},
		{
			"trailer line of a body, with no URL",
			fmt.Errorf("read: %w", textproto.ProtocolError(`malformed MIME header line: "s3cret"`)),
			"read: malformed MIME header line: [redacted]",
		},
		{"flattened, after a URL", errors.New(`Get "https://h/p": malformed MIME header line: "s3cret"`), flat},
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
			requireStable(t, got)
		})
	}
}

// requireStable fails t unless a second pass over err, a result of Error, changes nothing.
func requireStable(t *testing.T, err error) {
	t.Helper()
	if again := Error(err); again != err {
		t.Errorf("Error of %q = %q, want the error itself", err, again)
	}
	if wrapped := fmt.Errorf("daemon: %w", err); Error(wrapped) != wrapped {
		t.Errorf("Error of %q = %q, want the error itself", wrapped, Error(wrapped))
	}
}

// An error redacted by itself is judged again below a message with a URL, where what it quotes may be
// what a server sent.
func TestErrorJudgesARedactedErrorBelowAURL(t *testing.T) {
	token := &url.Error{Op: "Get", URL: "https://h/p?s3cret", Err: io.EOF}
	inner := Error(errors.Join(errors.New(`malformed line: "s3cret"`), token))
	got := Error(fmt.Errorf("GET https://h/p: %w", inner)).Error()
	if want := "GET https://h/p: malformed line: [redacted]\nGet \"https://h/p[redacted]\": EOF"; got != want {
		t.Errorf("Error = %s\nwant    %s", got, want)
	}
}

func TestRedactorErrorAppliesTheHTTPPolicyOnly(t *testing.T) {
	err := &url.Error{Op: "Get", URL: "https://h/p?access_token=s3cret", Err: io.EOF}
	const clean = `Get "https://h/p[redacted]": EOF`
	tests := []struct {
		name string
		red  Redaction
		want string
	}{
		{"zero", NewRedaction(), err.Error()},
		{"every other rule", NewRedaction().Identity().Health().Payment().Keys("token").Prefixes("ghp_"), err.Error()},
		{"HTTP", NewRedaction().HTTP(), clean},
		{"HTTP before another rule", NewRedaction().HTTP().Keys("token"), clean},
		{"HTTP merged in", NewRedaction().Identity().With(NewRedaction().HTTP()), clean},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := New(tt.red).Error(err)
			if got.Error() != tt.want || !errors.Is(got, err) {
				t.Errorf("Error = %v, want %s, wrapping the error", got, tt.want)
			}
		})
	}
}

// A credential is placed in every part of a URL that can hold one, printed in every way an error
// prints a URL.
func TestErrorTextHoldsNoURLCredentialHoweverItIsPrinted(t *testing.T) {
	urls := []string{
		"https://s3cret@h/p", "https://u:s3cret@h:1/p", "https://s3cret:***@h/p", "//s3cret@h/p", "//u:s3cret@h/p", "u:s3cret@h:1",
		"https://u:s3cret/x@h/p", "https://u:a s3cret@h/p", "u:a s3cret@h:1", "https:// s3cret@h/p",
		"https://u:s3cret\n@h/p", "https://u:s3cret: x@h/p", "https://h/p?k=a: s3cret", "https://h/p?k=a\ns3cret", "cb%zz? k=s3cret", `https://u:a"s3cret@h/p`,
		"https://h/p?s3cret", "https://h/p?k=s3cret&b=2", "https://h?k=s3cret", "https://h/p?k=a s3cret", `https://h/p?k="a" s3cret`,
		"https://h/p?next=https://u:s3cret@h/", "/p?k=s3cret", "p?k=s3cret", "?s3cret", "/p x ? s3cret",
		"https://h/p#s3cret", "https://h/p #k=s3cret", "/p%zz #k=s3cret", "p%zz #k=s3cret", "#s3cret", `https://h/p?k=\s3cret`,
	}
	escapeSlashes := func(s string) string { return strings.ReplaceAll(strconv.Quote(s), "/", `\/`) }
	quotings := map[string]func(string) string{
		"raw":            func(s string) string { return s },
		"quoted":         strconv.Quote,
		"quoted twice":   func(s string) string { return strconv.Quote("Get " + strconv.Quote(s) + ": refused") },
		"escaped slash":  escapeSlashes,
		"escaped, twice": func(s string) string { return strconv.Quote(escapeSlashes(s)) },
	}
	wrappers := []string{
		"%s", "GET %s: refused", "no answer (%s), giving up", `{"url":%s,"ok":false}`, "first\nGET %s\nlast",
		"key=%s is down", `5" disk %s: gone`, `member "worker #2" at /run/x: is it up? %s`, "tried https://h/a, %s",
		"update: GET /p: unexpected status 403: a\n%s\nb",
	}
	for quoting, quote := range quotings {
		for _, wrapper := range wrappers {
			for _, u := range urls {
				text := fmt.Sprintf(wrapper, quote(u))
				cause := errors.New("boom")
				clean := ErrorText(text)
				if again := ErrorText(clean); again != clean {
					t.Errorf("ErrorText of %q = %q, want it unchanged", clean, again)
				}
				for _, got := range []error{
					errors.New(clean), Error(errors.New(text)), Error(fmt.Errorf("%s: %w", text, cause)),
					Error(&url.Error{Op: "Get", URL: u, Err: errors.New(text)}),
					Error(&url.Error{Op: "Get", URL: "https://h/a", Err: &url.Error{Op: "Get", URL: u, Err: cause}}),
				} {
					if strings.Contains(got.Error(), "s3cret") {
						t.Errorf("%s: %s gives %s, still holds the credential", quoting, text, got)
					}
					requireStable(t, got)
				}
			}
		}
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
		errors.New(`open "C:\dir": 5" disk // a\tb`),
		errors.New(`daemon: worker #2 (#3) failed: "#4"`),
		errors.New("lookup host: no such host"),
		errors.New("dial tcp 10.0.0.1:443: connect: connection refused"),
		errors.New("update: GET https://h/p: unexpected status 404"),
		errors.New("mail me@example"),
		errors.New("open /etc/systemd/system/tool@a.service: no such file or directory"),
		errors.New("no answer after 1m30s\nis /run/x.sock there?"),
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
		{"relative Location", "HTTP/1.1 302 Found\r\nLocation: /x%zz?sig=s3cret\r\n\r\n", `*errors.errorString [redacted]`},
		{"relative Location with a fragment after a space", "HTTP/1.1 302 Found\r\nLocation: /cb%zz #access_token=s3cret\r\n\r\n", `*errors.errorString [redacted]`},
		{"absolute Location", "HTTP/1.1 302 Found\r\nLocation: https://u:s3cret@cdn.example/%zz?sig=s3cret\r\n\r\n", `*errors.errorString [redacted]`},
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
			if strings.Contains(got, "s3cret") || !strings.Contains(got, tt.want) || !strings.Contains(got, `Get "`+srv.URL+`/start[redacted]"`) {
				t.Errorf("Error = %s\nwant the request's URL stripped and %s", got, tt.want)
			}
		})
	}
}
