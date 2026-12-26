package urlredact

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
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
		// A query or a fragment: what is before it stays.
		{"query token", urlErr("https://h/p?access_token=s3cret&b=2&flag"), line("https://h/p[redacted]")},
		{"bare query token", urlErr("https://h/p?s3cret"), line("https://h/p[redacted]")},
		{"port and escaped path", urlErr("https://h:8443/a%20b?s3cret"), line("https://h:8443/a%20b[redacted]")},
		{"nested wrap", fmt.Errorf("daemon: member %q: %w", "a", urlErr("https://h/p?token=s3cret")), `daemon: member "a": ` + line("https://h/p[redacted]")},
		{
			"joined branches",
			errors.Join(errors.New("first"), urlErr("https://h/a?k=s3cret"), urlErr("https://h/b?k=s3cret")),
			"first\n" + line("https://h/a[redacted]") + "\n" + line("https://h/b[redacted]"),
		},
		{"query holding a quote", urlErr(`https://h/p?k="s3cret"`), line("https://h/p[redacted]")},
		{"query holding a space", urlErr("https://h/p?k=a s3cret"), line("https://h/p[redacted]")},
		{"query holding a colon and a space", urlErr("https://h/p?k=a: s3cret"), line("https://h/p[redacted]")},
		{"no scheme, query", urlErr("%zz/p?access_token=s3cret#f"), line("%zz/p[redacted]")},
		{"no scheme, fragment", urlErr("%zz/p#access_token=s3cret"), line("%zz/p[redacted]")},
		{"no slash, query", quoted("cb%zz?s3cret"), inQuotes("cb%zz[redacted]")},
		{"no slash, fragment", quoted("cb%zz#s3cret"), inQuotes("cb%zz[redacted]")},
		{"fragment alone", quoted("#access_token=s3cret"), inQuotes("[redacted]")},
		{"path with a hash", quoted("/data/c#/app.db"), inQuotes("/data/c[redacted]")},

		// One URL that starts another.
		{
			"prefix of a later URL",
			errors.Join(urlErr("https://h/leave?node=a"), urlErr("https://h/leave?node=a&access_token=s3cret")),
			line("https://h/leave[redacted]") + "\n" + line("https://h/leave[redacted]"),
		},
		{
			"prefix of an earlier URL",
			errors.Join(urlErr("https://h/leave?node=a&access_token=s3cret"), urlErr("https://h/leave?node=a")),
			line("https://h/leave[redacted]") + "\n" + line("https://h/leave[redacted]"),
		},
		{
			"prefix with userinfo",
			errors.Join(urlErr("https://u:s3cret@h/v1"), urlErr("https://u:s3cret@h/v1/x?token=s3cret")),
			line("[redacted]") + "\n" + line("[redacted]"),
		},
		{
			"prefix holding a quote, named both quoted and raw",
			errors.Join(urlErr(`https://h/p?k="a"`),
				fmt.Errorf(`sent %s: %w`, `https://h/p?k="a"&access_token=s3cret`, urlErr(`https://h/p?k="a"&access_token=s3cret`))),
			line("https://h/p[redacted]") + "\nsent https://h/p[redacted]: " + line("https://h/p[redacted]"),
		},

		// A URL outside quotes, which ends no earlier than its clause.
		{"unquoted query", bare("https://h/p?token=s3cret"), inBare("https://h/p[redacted]")},
		{"unquoted query holding a space", bare("https://h/p?k=a s3cret"), inBare("https://h/p[redacted]")},
		{"unquoted relative URL", bare("/tool.tar.gz?token=s3cret"), inBare("/tool.tar.gz[redacted]")},
		{"unquoted userinfo", bare("https://u:s3cret@h/p"), inBare("[redacted]")},
		{"unquoted URL in brackets", errors.New("no answer (https://h/p?token=s3cret), giving up"), "no answer (https://h/p[redacted]"},
		{"unquoted URL after a key", errors.New("dsn=postgres://u:s3cret@h/db is down"), "[redacted]"},
		{"unquoted URL in the query of a path", bare("/cb?token=s3cret&next=https://h/p"), inBare("/cb[redacted]")},
		{"query before a URL with userinfo", bare("/cb?token=s3cret next https://u:s3cret@h/p"), inBare("/cb[redacted]")},
		{"several unquoted URLs", errors.New("https://h/a?s3cret then https://h/b?s3cret"), "https://h/a[redacted]"},
		{"unquoted URLs joined by a comma", errors.New("tried https://h/a,https://u:s3cret@h/b"), "tried [redacted]"},
		{
			"masked password beside the raw URL",
			fmt.Errorf("update: GET %s: timed out: %w", "https://u:s3cret@h/x?token=s3cret", urlErr("https://u:***@h/x?token=s3cret")),
			"update: GET [redacted]: timed out: " + line("[redacted]"),
		},

		// A userinfo: nothing in the URL is known to be free of it.
		{"userinfo password and fragment", urlErr("https://me:s3cret@h/p#access_token=s3cret"), line("[redacted]")},
		{"username-only token", urlErr("https://s3cret@h/p"), line("[redacted]")},
		{"userinfo of an unparseable URL", urlErr("https://me:s3cret@[::1/p?access_token=s3cret#f"), line("[redacted]")},
		{"password holding a slash", bare("https://u:s3cret/x@h/p"), inBare("[redacted]")},
		{"password holding a question mark", bare("https://u:s3cret?x@h/p"), inBare("[redacted]")},
		{"password holding a hash", bare("https://u:s3cret#x@h/p"), inBare("[redacted]")},
		{"password holding an at sign", bare("https://u:s3cret@s3cret@h/p"), inBare("[redacted]")},
		{"username holding a slash", urlErr("https://s3cret/x@h/p"), line("[redacted]")},
		{"username holding a space", bare("https://s3cret x@h/p"), inBare("[redacted]")},
		{"masked username holding a question mark", urlErr("https://s3cret?x:***@h/p"), line("[redacted]")},
		{"scheme-relative URL", quoted("//s3cret@h/%zz"), inQuotes("[redacted]")},
		{"URL without a scheme name", quoted("://u:s3cret@h/p"), inQuotes("[redacted]")},
		{
			"proxy address without a scheme",
			errors.New(`invalid proxy address "user_name:s3/s3cret@proxy:3128": parse "user_name:s3/s3cret@proxy:3128": first path segment in URL cannot contain colon`),
			`invalid proxy address "[redacted]": parse "[redacted]": first path segment in URL cannot contain colon`,
		},
		{"password the parse error quotes as a port", portErr, `parse "[redacted]": invalid port [redacted]`},

		// A quoted string that is not a URL alone.
		{
			"relative Location",
			errors.New(`failed to parse Location header "/x%zz?sig=s3cret": parse "/x%zz?sig=s3cret": invalid URL escape "%zz"`),
			`failed to parse Location header "/x%zz[redacted]": parse "/x%zz[redacted]": invalid URL escape "%zz"`,
		},
		{
			"relative Location with a fragment after a space",
			errors.New(`failed to parse Location header "/cb%zz #access_token=s3cret": parse "/cb%zz #access_token=s3cret": invalid URL escape "%zz"`),
			`failed to parse Location header "/cb%zz [redacted]": parse "/cb%zz [redacted]": invalid URL escape "%zz"`,
		},
		{"numeric fragment after a space", quoted("/cb%zz #123456"), inQuotes("/cb%zz [redacted]")},
		{"relative URL holding quotes", quoted(`/x"y%zz?k="s3cret"`), inQuotes(`/x\"y%zz[redacted]`)},
		{"text before the URL", quoted("Location: https://u:s3cret@h/p?sig=a s3cret"), inQuotes("Location: [redacted]")},
		{"several quoted URLs", fmt.Errorf("%q", []string{"https://h/a?s3cret", "https://s3cret@h/b"}), `["[redacted]`},
		{
			"quoted error text that quotes its URLs",
			quoted(`Get "https://h/p?k=\"a\" s3cret": then "https://h/b?s3cret"`),
			inQuotes(`Get \"https://h/p[redacted]`),
		},
		{
			"quoted error text that quotes a header line",
			quoted(`malformed MIME header line: "Set-Cookie: id=s3cret"`),
			`in "malformed MIME header line: [redacted]`,
		},
		{"JSON", errors.New(`got {"url":"https://h/p?sig=s3cret","ok":false}`), `got {"url":"https://h/p[redacted]`},
		{"JSON with escaped slashes", errors.New(`got {"url":"https:\/\/u:s3cret@h\/p"}`), `got {"url"[redacted]`},
		{
			"an unpaired quote on an earlier line",
			errors.Join(errors.New(`body {"a`), urlErr("https://h/p?k=a s3cret")),
			"body {\"a\n" + line("https://h/p[redacted]"),
		},
		{"an unpaired quote before the URL", errors.New(`5" disk "https://h/p?k=a s3cret": gone`), `5" disk "https://h/p[redacted]": gone`},

		// The body of an update.StatusError, which has no end.
		{
			"plain body",
			errors.New("update: GET https://h/p?token=s3cret: unexpected status 404: Cannot GET /p?token=s3cret"),
			"update: GET https://h/p[redacted]: unexpected status 404: [redacted]",
		},
		{
			"body of several lines",
			errors.New("update: GET https://h/p: unexpected status 500: oops\n\nid: s3cret\n"),
			"update: GET https://h/p: unexpected status 500: [redacted]",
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

// A credential is placed in every part of a URL that can hold one, printed in every way an error
// prints a URL.
func TestTextHoldsNoURLCredentialHoweverItIsPrinted(t *testing.T) {
	urls := []string{
		"https://s3cret@h/p", "https://u:s3cret@h:1/p", "https://s3cret:***@h/p", "//s3cret@h/p", "//u:s3cret@h/p", "u:s3cret@h:1",
		"https://u:s3cret/x@h/p", "https://u:a s3cret@h/p", `https://u:a"s3cret@h/p`,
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
				if got := Text(text); strings.Contains(got, "s3cret") {
					t.Errorf("%s: Text(%s) = %s, still holds the credential", quoting, text, got)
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
		errors.New(`open "C:\dir": 5" disk // "a\tb" me@example`),
		errors.New(`daemon: worker #2 (#3) failed: "#4"`),
		errors.New("lookup host: no such host"),
		errors.New("dial tcp 10.0.0.1:443: connect: connection refused"),
		errors.New("update: GET https://h/p: unexpected status 404"),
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
		{"relative Location", "HTTP/1.1 302 Found\r\nLocation: /x%zz?sig=s3cret\r\n\r\n", `Location header "/x%zz[redacted]"`},
		{"relative Location with a fragment after a space", "HTTP/1.1 302 Found\r\nLocation: /cb%zz #access_token=s3cret\r\n\r\n", `Location header "/cb%zz [redacted]"`},
		{"absolute Location", "HTTP/1.1 302 Found\r\nLocation: https://u:s3cret@cdn.example/%zz?sig=s3cret\r\n\r\n", `Location header "[redacted]"`},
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
