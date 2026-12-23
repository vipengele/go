package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	"go.vipengele.org/httpclient/httpclienttest"
)

func logAll() LogConfig {
	return LogConfig{RequestHeaders: true, RequestBody: true, ResponseHeaders: true, ResponseBody: true}
}

// withLog returns c logging what cfg names.
func withLog(t *testing.T, c *Client, cfg LogConfig) *Client {
	t.Helper()

	c, err := c.With(WithLogConfig(cfg))
	if err != nil {
		t.Fatal(err)
	}

	return c
}

// serverClient returns a Client on a server running h, logging what cfg names, and its records.
func serverClient(t *testing.T, cfg LogConfig, h http.HandlerFunc) (*Client, *logtest.Recorder) {
	t.Helper()

	server := httptest.NewServer(h)
	t.Cleanup(server.Close)

	logger, rec := recordingLogger()

	c, err := New(WithBaseURL(server.URL), WithLogger(logger), WithLogConfig(cfg))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(c.CloseIdleConnections)

	return c, rec
}

// requireContent fails t unless the record holds the body want under key, or the size want when it
// is an int, and not the other. A nil want is neither.
func requireContent(t *testing.T, r logtest.Record, key string, want any) {
	t.Helper()

	var body, size any

	switch w := want.(type) {
	case string:
		body = w
	case int:
		size = int64(w)
	}

	got := r.Attrs[key]
	if raw, ok := got.(json.RawMessage); ok {
		got = string(raw)
	}

	if got != body || r.Attrs[key+"_size"] != size {
		t.Errorf("%s = %v, size = %v, want %v", key, got, r.Attrs[key+"_size"], want)
	}
}

func TestLoggedContent(t *testing.T) {
	t.Parallel()

	const (
		reqHeader  = "http.request.headers.X-Req"
		respHeader = "http.response.headers.X-Resp"
		reqBody    = "http.request.body"
		respBody   = "http.response.body"
	)

	for name, tc := range map[string]struct {
		cfg  LogConfig
		body string
		want map[string]any
	}{
		"nothing": {LogConfig{}, "in", nil},
		"each": {logAll(), "in", map[string]any{
			reqHeader: "a", respHeader: "b", reqBody: "in", respBody: `{"out":1}`,
		}},
		"request headers":  {LogConfig{RequestHeaders: true}, "in", map[string]any{reqHeader: "a"}},
		"request body":     {LogConfig{RequestBody: true}, "in", map[string]any{reqBody: "in"}},
		"response headers": {LogConfig{ResponseHeaders: true}, "in", map[string]any{respHeader: "b"}},
		"response body":    {LogConfig{ResponseBody: true}, "in", map[string]any{respBody: `{"out":1}`}},
		"at the cap": {LogConfig{RequestBody: true, ResponseBody: true, MaxBodyBytes: 9}, "123456789", map[string]any{
			reqBody: "123456789", respBody: `{"out":1}`,
		}},
		"over the cap": {LogConfig{RequestBody: true, ResponseBody: true, MaxBodyBytes: 8}, "123456789", map[string]any{
			reqBody: 9, respBody: 9,
		}},
		"no cap": {LogConfig{RequestBody: true, MaxBodyBytes: -1}, strings.Repeat("a", 1<<20), map[string]any{
			reqBody: strings.Repeat("a", 1<<20),
		}},
		"no request body": {LogConfig{RequestBody: true}, "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			engine := httpclienttest.New(t, httpclienttest.Respond(200, `{"out":1}`, httpclienttest.Header("X-Resp", "b")))
			c, rec := loggedClient(t, engine)
			c = withLog(t, c, tc.cfg)

			if err := c.Post("/").Header("X-Req", "a").BodyBytes([]byte(tc.body), "text/plain").Do(t.Context()); err != nil {
				t.Fatal(err)
			}

			if got := string(engine.Bodies()[0]); got != tc.body {
				t.Errorf("sent %d bytes, want %d", len(got), len(tc.body))
			}

			got := onlyRecord(t, rec)
			requireContent(t, got, reqBody, tc.want[reqBody])
			requireContent(t, got, respBody, tc.want[respBody])

			for _, key := range []string{reqHeader, respHeader} {
				if got.Attrs[key] != tc.want[key] {
					t.Errorf("%s = %v, want %v", key, got.Attrs[key], tc.want[key])
				}
			}
		})
	}
}

// The rules of the logger decide what a record shows of the headers and the bodies.
func TestLoggedContentIsRedacted(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	opts := logging.Options{Writer: &out, Format: logging.FormatJSON}
	opts.Redaction = opts.Redaction.HTTP().Keys("password")

	logger, err := logging.New(opts)
	if err != nil {
		t.Fatal(err)
	}

	c, err := New(WithBaseURL(logBase), WithLogger(logger), WithLogConfig(logAll()),
		WithEngine(httpclienttest.New(t, httpclienttest.Respond(200, "password=hunter2",
			httpclienttest.Header("Content-Type", "text/plain"), httpclienttest.Header("Set-Cookie", "hunter2")))))
	if err != nil {
		t.Fatal(err)
	}

	err = c.Post("/").Header("Authorization", "Bearer hunter2").
		BodyJSON(map[string]string{"password": "hunter2", "user": "ann"}).Do(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	line := out.String()
	if strings.Contains(line, "hunter2") {
		t.Errorf("record = %s, want no secret", line)
	}

	for _, want := range []string{
		`"http":{"method":"POST",`, `"request.headers":{"Authorization":"[REDACTED:credential]"`,
		`"request.body":{"password":"[REDACTED]","user":"ann"}`, `"response.body_size":16`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("record = %s, want %s", line, want)
		}
	}
}

// The record holds the last send, whichever Filter repeated it.
func TestLoggedRequestIsTheLastSend(t *testing.T) {
	t.Parallel()

	respond := httpclienttest.Respond
	first := httpclienttest.Header("X-Try", "1")

	for name, tc := range map[string]struct {
		filter func(*testing.T) Filter
		steps  []httpclienttest.Step
	}{
		"retry": {func(t *testing.T) Filter { return retryOf(t, 2) },
			[]httpclienttest.Step{respond(503, "busy", first), respond(200, "ok")}},
		"auth": {func(t *testing.T) Filter { return authOf(t) },
			[]httpclienttest.Step{respond(401, "no", first), respond(200, "ok")}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			engine := httpclienttest.New(t, tc.steps...)
			c, rec := loggedClient(t, engine, tc.filter(t))
			c = withLog(t, c, logAll())

			opened := 0
			body := func() (io.ReadCloser, error) {
				opened++

				return io.NopCloser(strings.NewReader(strings.Repeat("x", opened))), nil
			}

			if err := c.Put("/").Body(body, "text/plain").Do(t.Context()); err != nil {
				t.Fatal(err)
			}

			if opened != 2 {
				t.Errorf("body opened %d times, want 2", opened)
			}

			got := onlyRecord(t, rec)
			requireContent(t, got, "http.request.body", "xx")
			requireContent(t, got, "http.response.body", "ok")

			if try, ok := got.Attrs["http.response.headers.X-Try"]; ok {
				t.Errorf("X-Try = %v, want the headers of the last response", try)
			}

			if name == "auth" {
				want := engine.Requests()[1].Header.Get("Authorization")
				if got := got.Attrs["http.request.headers.Authorization"]; got != want {
					t.Errorf("Authorization = %v, want %v", got, want)
				}
			}
		})
	}
}

// A send the Engine refuses never happened, so the record shows no request.
func TestLoggedRequestNotSent(t *testing.T) {
	t.Parallel()

	c, rec := loggedClient(t, NewEngine(RedirectPolicy{}))
	c = withLog(t, c, logAll())

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, logBase, strings.NewReader("in"))
	if err != nil {
		t.Fatal(err)
	}

	req.Host = "other.test"
	req.Header.Set("X-Req", "a")

	resp, err := c.RoundTrip(req)
	if err == nil {
		_ = resp.Body.Close()

		t.Fatal("err = nil")
	}

	got := onlyRecord(t, rec)
	requireContent(t, got, "http.request.body", nil)

	if h, ok := got.Attrs["http.request.headers.X-Req"]; ok {
		t.Errorf("X-Req = %v, want none", h)
	}
}

// net/http opens the body again to follow a 307, and the record holds what the last hop sent.
func TestLoggedRequestBodyOfARedirect(t *testing.T) {
	t.Parallel()

	c, rec := serverClient(t, LogConfig{RequestBody: true}, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/from" {
			_, _ = io.Copy(io.Discard, r.Body)
			http.Redirect(w, r, "/to", http.StatusTemporaryRedirect)

			return
		}

		_, _ = io.Copy(w, r.Body)
	})

	opened := 0

	text, err := c.Post("/from").Body(func() (io.ReadCloser, error) {
		opened++

		return io.NopCloser(strings.NewReader(strings.Repeat("x", opened))), nil
	}, "text/plain").Text(t.Context())
	if err != nil || text != "xx" {
		t.Fatalf("text = %q, err = %v, want the replayed body", text, err)
	}

	requireContent(t, onlyRecord(t, rec), "http.request.body", "xx")
}

// A replay that is opened and never read, as when the redirect is refused, leaves the copy of what
// was sent.
func TestLoggedRequestBodyKeepsWhatWasSent(t *testing.T) {
	t.Parallel()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, logBase, strings.NewReader("in"))
	if err != nil {
		t.Fatal(err)
	}

	sent, body := logRequestBody(req, unlimited)
	if sent.ContentLength != 2 || req.Body == sent.Body {
		t.Fatalf("ContentLength = %d, want 2 on a clone", sent.ContentLength)
	}

	if _, err := io.ReadAll(sent.Body); err != nil {
		t.Fatal(err)
	}

	replay, err := sent.GetBody()
	if err != nil {
		t.Fatal(err)
	}

	if got := body.attrs("body"); len(got) != 1 || got[0].Key != "body" {
		t.Errorf("attrs = %v, want the body sent", got)
	}

	if _, err := replay.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}

	// A late read of the first hop's body is not part of the replay.
	_, _ = sent.Body.Read(make([]byte, 1))

	if got := body.attrs("body"); len(got) != 1 || !got[0].Equal(slog.Int64("body_size", 1)) {
		t.Errorf("attrs = %v, want body_size 1", got)
	}
}

func TestLoggedRequestBodyThatCannotBeReopened(t *testing.T) {
	t.Parallel()

	broken := errors.New("gone")

	for name, tc := range map[string]struct {
		body io.ReadCloser
		err  error
	}{
		"error":  {nil, broken},
		"NoBody": {http.NoBody, nil},
		"nil":    {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, logBase, strings.NewReader("in"))
			if err != nil {
				t.Fatal(err)
			}

			req.GetBody = func() (io.ReadCloser, error) { return tc.body, tc.err }

			sent, _ := logRequestBody(req, unlimited)

			if got, err := sent.GetBody(); got != tc.body || !errors.Is(err, tc.err) {
				t.Errorf("GetBody = %v, %v, want %v, %v", got, err, tc.body, tc.err)
			}
		})
	}
}

// A GetBody the request does not have would let net/http replay a body that can be read once.
func TestLoggedRequestWithoutGetBody(t *testing.T) {
	t.Parallel()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, logBase, io.NopCloser(strings.NewReader("in")))
	if err != nil {
		t.Fatal(err)
	}

	if sent, _ := logRequestBody(req, unlimited); sent.GetBody != nil {
		t.Error("GetBody is set, want nil")
	}
}

// The server answers while net/http is still sending the body, so the record written then holds the
// size of what was sent, and the copy goes on beside it.
func TestLoggedRequestBodyStillBeingSent(t *testing.T) {
	t.Parallel()

	c, rec := serverClient(t, LogConfig{RequestBody: true}, func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		_, _ = io.ReadFull(r.Body, make([]byte, 5))
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		_, _ = io.Copy(w, r.Body)
	})

	pr, pw := io.Pipe()

	go func() { _, _ = io.WriteString(pw, "first") }()

	resp, err := c.Post("/").Body(func() (io.ReadCloser, error) { return pr, nil }, "text/plain").Response(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	defer closeQuietly(resp.Body)

	requireContent(t, onlyRecord(t, rec), "http.request.body", 5)

	go func() {
		_, _ = io.WriteString(pw, "second")
		_ = pw.Close()
	}()

	if rest, err := io.ReadAll(resp.Body); err != nil || string(rest) != "second" {
		t.Errorf("rest = %q, err = %v, want the body sent whole", rest, err)
	}
}

func TestLoggedBodyKeepsTrailers(t *testing.T) {
	t.Parallel()

	c, rec := serverClient(t, logAll(), func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		w.Header().Set("Trailer", "X-Echo")
		_, _ = w.Write(body)
		w.Header().Set("X-Echo", r.Trailer.Get("X-Checksum"))
	})

	trailer := http.Header{"X-Checksum": nil}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, c.baseURL.String(),
		&trailerBody{data: strings.NewReader("payload"), trailer: trailer})
	if err != nil {
		t.Fatal(err)
	}

	req.Trailer = trailer

	resp, err := c.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if got := resp.Trailer.Get("X-Echo"); got != "sum" {
		t.Errorf("trailer = %q, want sum", got)
	}

	got := onlyRecord(t, rec)
	requireContent(t, got, "http.request.body", "payload")
	requireContent(t, got, "http.response.body", "payload")
}

func TestLoggedResponseBodyCutShort(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		status int
		read   func(context.Context, *Client) error
		want   int
	}{
		"terminal cap": {200, func(ctx context.Context, c *Client) error {
			return c.Get("/").MaxResponseBytes(4).Do(ctx)
		}, 5},
		"error body cap": {500, func(ctx context.Context, c *Client) error {
			return c.Get("/").MaxResponseErrorBytes(4).Do(ctx)
		}, 5},
		"direct": {200, func(ctx context.Context, c *Client) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, logBase, nil)
			if err != nil {
				return err
			}

			resp, err := c.RoundTrip(req)
			if err != nil {
				return err
			}

			_, _ = io.ReadFull(resp.Body, make([]byte, 3))

			return errors.Join(resp.Body.Close(), errors.New("cut short"))
		}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			engine := TransportFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: tc.status, ContentLength: -1, Body: io.NopCloser(strings.NewReader("0123456789")),
				}, nil
			})
			c, rec := loggedClient(t, engine)

			if err := tc.read(t.Context(), withLog(t, c, logAll())); err == nil {
				t.Fatal("err = nil")
			}

			requireContent(t, onlyRecord(t, rec), "http.response.body", tc.want)
		})
	}
}

// JSON stops at the end of its value, which is also the end of a body of a known length.
func TestLoggedResponseBodyOfJSON(t *testing.T) {
	t.Parallel()

	c, rec := loggedClient(t, httpclienttest.New(t, httpclienttest.Respond(200, `{"a":1}`)))

	var out any
	if err := withLog(t, c, logAll()).Get("/").JSON(t.Context(), &out); err != nil {
		t.Fatal(err)
	}

	requireContent(t, onlyRecord(t, rec), "http.response.body", `{"a":1}`)
}

// The record waits for Close and is written once.
func TestLoggedResponseBodyIsRecordedOnClose(t *testing.T) {
	t.Parallel()

	c, rec := loggedClient(t, httpclienttest.New(t, httpclienttest.Respond(200, "out")))

	resp, err := withLog(t, c, logAll()).Get("/").Response(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}

	rec.RequireNone(t, slog.LevelDebug)

	_ = resp.Body.Close()
	_ = resp.Body.Close()
	_, _ = resp.Body.Read(make([]byte, 1))

	requireContent(t, onlyRecord(t, rec), "http.response.body", "out")
}

// Close ends a read blocked on a silent peer, and the record does not wait for that read.
func TestLoggedResponseBodyClosedDuringARead(t *testing.T) {
	t.Parallel()

	pr, pw := io.Pipe()
	engine := TransportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, ContentLength: -1, Body: pr}, nil
	})

	c, rec := loggedClient(t, engine)

	resp, err := withLog(t, c, logAll()).Get("/").Response(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	reading, ended := make(chan struct{}), make(chan struct{})

	go func() {
		defer close(ended)

		buf := make([]byte, 8)
		_, _ = resp.Body.Read(buf)

		close(reading)

		_, _ = resp.Body.Read(buf)
	}()

	_, _ = io.WriteString(pw, "abc")
	<-reading

	_ = resp.Body.Close()
	<-ended

	requireContent(t, onlyRecord(t, rec), "http.response.body", 3)
}

func TestLoggedResponseWithoutABodyIsRecordedAtOnce(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]io.ReadCloser{"nil": nil, "NoBody": http.NoBody} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, rec := loggedClient(t, TransportFunc(func(req *http.Request) (*http.Response, error) {
				if req.Body != http.NoBody {
					t.Errorf("request body = %T, want http.NoBody", req.Body)
				}

				return &http.Response{StatusCode: 204, Body: body}, nil
			}))

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, logBase, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}

			resp, err := withLog(t, c, logAll()).RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}

			if resp.Body != body {
				t.Errorf("body = %v, want %v", resp.Body, body)
			}

			got := onlyRecord(t, rec)
			requireContent(t, got, "http.request.body", nil)
			requireContent(t, got, "http.response.body", nil)
		})
	}
}

func TestLoggedUpgradeIsRecordedAtOnce(t *testing.T) {
	t.Parallel()

	serverURL, _ := upgradeServer(t)
	logger, rec := recordingLogger()

	c, err := New(WithLogger(logger), WithLogConfig(logAll()))
	if err != nil {
		t.Fatal(err)
	}

	resp, err := c.Get(serverURL).Header("Connection", "Upgrade").Header("Upgrade", "echo").Response(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	defer closeQuietly(resp.Body)

	got := onlyRecord(t, rec)
	requireContent(t, got, "http.response.body", nil)

	if got.Attrs["http.status"] != int64(http.StatusSwitchingProtocols) {
		t.Errorf("http.status = %v, want 101", got.Attrs["http.status"])
	}

	if _, ok := resp.Body.(io.ReadWriteCloser); !ok {
		t.Errorf("body = %T, want an io.ReadWriteCloser", resp.Body)
	}

	if _, ok := resp.Body.(closeWriter); !ok {
		t.Errorf("body = %T, want a CloseWrite method", resp.Body)
	}
}

func TestLoggedEmptyBodyHasNoAttribute(t *testing.T) {
	t.Parallel()

	engine := TransportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, ContentLength: -1, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	c, rec := loggedClient(t, engine)

	if err := withLog(t, c, logAll()).Get("/").Do(t.Context()); err != nil {
		t.Fatal(err)
	}

	requireContent(t, onlyRecord(t, rec), "http.response.body", nil)
}

// A Content-Length of 0 on a request with a body means the length is unknown, so a body that is not
// read is not known to be empty, and the record holds the size of what was read.
func TestLoggedUnreadBodyOfUnknownLength(t *testing.T) {
	t.Parallel()

	c, rec := loggedClient(t, TransportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	}))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, logBase, io.NopCloser(strings.NewReader("in")))
	if err != nil {
		t.Fatal(err)
	}

	resp, err := withLog(t, c, logAll()).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	requireContent(t, onlyRecord(t, rec), "http.request.body", 0)
}

// neverEnding is a reader without an end.
type neverEnding struct{}

func (neverEnding) Read(p []byte) (int, error) { return len(p), nil }

// A body past the cap is counted and none of it is kept.
func TestLoggedBodyKeepsNothingPastTheCap(t *testing.T) {
	t.Parallel()

	b := newLoggedBody(nil, 0, 1<<10)

	n, err := io.Copy(io.Discard, b.copy(io.NopCloser(io.LimitReader(neverEnding{}, 64<<20))))
	if err != nil {
		t.Fatal(err)
	}

	if b.data != nil || b.size != n {
		t.Errorf("kept %d bytes and counted %d, want 0 and %d", len(b.data), b.size, n)
	}
}
