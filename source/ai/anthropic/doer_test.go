package anthropic

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"go.vipengele.org/httpclient"
	"go.vipengele.org/httpclient/httpclienttest"
)

func send(t *testing.T, m *anthropicModel) error {
	t.Helper()
	return sendWith(t, context.Background(), m)
}

func sendWith(t *testing.T, ctx context.Context, m *anthropicModel) error {
	t.Helper()
	_, err := m.client.Messages.New(ctx, sdk.MessageNewParams{
		Model:     "m",
		MaxTokens: 16,
		Messages:  []sdk.MessageParam{sdk.NewUserMessage(sdk.NewTextBlock("hi"))},
	})
	return err
}

func buildModel(t *testing.T, c *httpclient.Client) *anthropicModel {
	t.Helper()
	m, err := New(c, testKey, "model=m;max_tokens=16")
	if err != nil {
		t.Fatal(err)
	}
	return m.(*anthropicModel)
}

func TestRequestIgnoresTheEnvironment(t *testing.T) {
	const leak = "env-leak-value"
	for _, name := range []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_CUSTOM_HEADERS",
		"ANTHROPIC_PROFILE", "ANTHROPIC_FEDERATION_RULE_ID", "ANTHROPIC_IDENTITY_TOKEN", "ANTHROPIC_IDENTITY_TOKEN_FILE",
		"ANTHROPIC_ORGANIZATION_ID", "ANTHROPIC_WORKSPACE_ID", "ANTHROPIC_SERVICE_ACCOUNT_ID",
	} {
		t.Setenv(name, leak)
	}
	c, tr := scriptedClient(t, nil, httpclienttest.Respond(200, messageJSON, httpclienttest.Header("Content-Type", "application/json")))
	if err := send(t, buildModel(t, c)); err != nil {
		t.Fatal(err)
	}
	req := tr.Requests()[0]
	if req.URL.Host != "api.anthropic.com" {
		t.Errorf("host = %q", req.URL.Host)
	}
	if strings.Contains(req.URL.String(), leak) {
		t.Errorf("url %q carries the environment", req.URL)
	}
	for k, vs := range req.Header {
		for _, v := range vs {
			if strings.Contains(v, leak) || strings.Contains(k, leak) {
				t.Errorf("header %s carries the environment", k)
			}
		}
	}
	if got := req.Header.Get("X-Api-Key"); got != testKey {
		t.Errorf("x-api-key = %q, want the key given", got)
	}
}

// repeatIdempotent repeats a request once when the response has status 529 and the request is marked
// Idempotent, as a retry filter does.
func repeatIdempotent() httpclient.Filter {
	return httpclient.NewFilter("repeat", httpclient.OrderRetry, func(next httpclient.Transport) httpclient.Transport {
		return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := next.RoundTrip(req)
			if err != nil || resp.StatusCode != 529 {
				return resp, err
			}
			if idem, _ := httpclient.Idempotent().Get(httpclient.AttributesFrom(req.Context())); !idem {
				return resp, nil
			}
			_ = resp.Body.Close()
			again := req.Clone(req.Context())
			if req.GetBody != nil {
				if again.Body, err = req.GetBody(); err != nil {
					return nil, err
				}
			}
			return next.RoundTrip(again)
		})
	})
}

func TestDoerMarksRequestsIdempotent(t *testing.T) {
	c, tr := scriptedClient(t, []httpclient.Option{httpclient.WithFilter(repeatIdempotent())},
		httpclienttest.Respond(529, `{"type":"error","error":{"type":"overloaded_error","message":"x"}}`),
		httpclienttest.Respond(200, messageJSON, httpclienttest.Header("Content-Type", "application/json")))
	if err := send(t, buildModel(t, c)); err != nil {
		t.Fatal(err)
	}
	if n := tr.Calls(); n != 2 {
		t.Errorf("attempts = %d, want 2", n)
	}
	if m := tr.Requests()[0].Method; m != http.MethodPost {
		t.Errorf("method = %s", m)
	}
}

// inspect runs f on each request that reaches the filter chain at OrderRetry.
func inspect(f func(*http.Request)) httpclient.Filter {
	return httpclient.NewFilter("inspect", httpclient.OrderRetry, func(next httpclient.Transport) httpclient.Transport {
		return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			f(req)
			return next.RoundTrip(req)
		})
	})
}

func TestDoerLeavesTheCallersAttributesUnmarked(t *testing.T) {
	var seen bool
	c, _ := scriptedClient(t, []httpclient.Option{httpclient.WithFilter(inspect(func(req *http.Request) {
		seen, _ = httpclient.Idempotent().Get(httpclient.AttributesFrom(req.Context()))
	}))}, httpclienttest.Respond(200, messageJSON, httpclienttest.Header("Content-Type", "application/json")))
	ctx := httpclient.WithAttributes(context.Background())
	if err := sendWith(t, ctx, buildModel(t, c)); err != nil {
		t.Fatal(err)
	}
	if !seen {
		t.Error("the request is not marked idempotent")
	}
	if idem, ok := httpclient.Idempotent().Get(httpclient.AttributesFrom(ctx)); ok || idem {
		t.Errorf("caller's Idempotent = %v, %v; want unset", idem, ok)
	}
}

func TestDoerRequestFollowsTheCallersCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(httpclient.WithAttributes(context.Background()))
	defer cancel()
	var err error
	stop := httpclient.NewFilter("stop", httpclient.OrderRetry, func(httpclient.Transport) httpclient.Transport {
		return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			cancel()
			err = req.Context().Err()
			return nil, err
		})
	})
	c, _ := scriptedClient(t, []httpclient.Option{httpclient.WithFilter(stop)})
	_ = sendWith(t, ctx, buildModel(t, c))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("request context error = %v, want context.Canceled", err)
	}
}

// endlessBody yields 'x' without end, counts the bytes read and records Close.
type endlessBody struct {
	read   int
	closed bool
}

func (b *endlessBody) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	b.read += len(p)
	return len(p), nil
}

func (b *endlessBody) Close() error {
	b.closed = true
	return nil
}

func TestDoerCapsAnErrorBody(t *testing.T) {
	body := &endlessBody{}
	swap := httpclient.NewFilter("swap", httpclient.OrderRetry, func(next httpclient.Transport) httpclient.Transport {
		return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := next.RoundTrip(req)
			if err == nil {
				_ = resp.Body.Close()
				resp.Body = body
			}
			return resp, err
		})
	})
	c, _ := scriptedClient(t, []httpclient.Option{httpclient.WithFilter(swap)}, httpclienttest.Respond(500, "x"))
	err := send(t, buildModel(t, c))
	var ae *sdk.Error
	if !errors.As(err, &ae) || ae.StatusCode != 500 {
		t.Fatalf("err = %v, want the SDK's 500", err)
	}
	if body.read > maxErrorBody {
		t.Errorf("read %d bytes, want at most %d", body.read, maxErrorBody)
	}
	if got := len(ae.RawJSON()); got > maxErrorBody {
		t.Errorf("raw body = %d bytes, want at most %d", got, maxErrorBody)
	}
	if !body.closed {
		t.Error("the original body is not closed")
	}
}

func TestDoerCapsTheBodyFromStatus400(t *testing.T) {
	for status, want := range map[int]int{399: maxErrorBody + 1, 400: maxErrorBody} {
		engine := httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: &endlessBody{}, Request: req}, nil
		})
		c, err := httpclient.New(httpclient.WithEngine(engine))
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://example.test/v1/messages", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := doer{client: c}.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody+1))
		_ = resp.Body.Close()
		if err != nil || len(got) != want {
			t.Errorf("status %d: read %d bytes (%v), want %d", status, len(got), err, want)
		}
	}
}

// capped returns an eventCappedBody over s that allows limit bytes per event, with Close recorded in closed.
func capped(s string, limit int, closed *bool) *eventCappedBody {
	return &eventCappedBody{body: closeRecorder{strings.NewReader(s), closed}, limit: limit}
}

type closeRecorder struct {
	io.Reader
	closed *bool
}

func (r closeRecorder) Close() error {
	if r.closed != nil {
		*r.closed = true
	}
	return nil
}

func TestEventCappedBodyFailsOnAnEventPastTheLimit(t *testing.T) {
	body := "event: content_block_delta\n" + strings.Repeat("data: xxxxxxxx\n", 20)
	_, err := io.ReadAll(capped(body, 100, nil))
	if !errors.Is(err, errEventTooLarge{}) {
		t.Fatalf("err = %v, want errEventTooLarge", err)
	}
	if err.Error() != "anthropic: response event exceeds the size limit" {
		t.Errorf("err = %q", err)
	}
	if n, err := capped(body, 100, nil).Read(make([]byte, len(body))); n != 0 || !errors.Is(err, errEventTooLarge{}) {
		t.Errorf("one read past the limit = %d bytes, %v; want 0 bytes, errEventTooLarge", n, err)
	}
}

func TestEventCappedBodyReadsManySmallEvents(t *testing.T) {
	body := strings.Repeat("event: ping\ndata: {\"type\":\"ping\"}\n\n", 1000)
	got, err := io.ReadAll(capped(body, 64, nil))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != body {
		t.Errorf("read %d bytes, want %d", len(got), len(body))
	}
}

func TestEventCappedBodyDelimiters(t *testing.T) {
	event := strings.Repeat("data: xxxxxxxx\n", 4) // 60 bytes
	for _, tc := range []struct {
		name, delim string
		resets      bool
	}{
		{"LF", "\n", true},              // the event's last "\n" and this one make "\n\n"
		{"CRLF", "\r\n", true},          // "\n\r\n"
		{"CRLF CRLF", "\r\n\r\n", true}, // a CRLF stream: the event's lines end in "\n", then two CRLF lines
		{"CR CR", "\r\r", false},        // the SDK splits lines at "\n" only, so no line ends here
	} {
		body := strings.Repeat(event+tc.delim, 10)
		for _, split := range []bool{false, true} {
			var r io.Reader = capped(body, 80, nil)
			if split {
				r = iotest.OneByteReader(r)
			}
			_, err := io.ReadAll(r)
			if tc.resets && err != nil {
				t.Errorf("%s (split %v): err = %v, want none", tc.name, split, err)
			}
			if !tc.resets && !errors.Is(err, errEventTooLarge{}) {
				t.Errorf("%s (split %v): err = %v, want errEventTooLarge", tc.name, split, err)
			}
		}
	}
}

func TestEventCappedBodyAllowsAnEventOfExactlyTheLimit(t *testing.T) {
	event := strings.Repeat("data: xxxxxxxx\n", 4) // 60 bytes
	for _, tc := range []struct {
		name, delim string
		limit       int
		fits        bool
	}{
		{"LF at the limit", "\n", len(event), true},
		{"CRLF at the limit", "\r\n", len(event), true},
		{"CRLF CRLF at the limit", "\r\n\r\n", len(event), true},
		{"LF one byte past", "\n", len(event) - 1, false},
		{"CRLF one byte past", "\r\n", len(event) - 1, false},
		{"CR then data at the limit", "\rx\n", len(event), false},
	} {
		body := strings.Repeat(event+tc.delim, 3)
		for _, split := range []bool{false, true} {
			var r io.Reader = capped(body, tc.limit, nil)
			if split {
				r = iotest.OneByteReader(r)
			}
			_, err := io.ReadAll(r)
			if tc.fits && err != nil {
				t.Errorf("%s (split %v): err = %v, want none", tc.name, split, err)
			}
			if !tc.fits && !errors.Is(err, errEventTooLarge{}) {
				t.Errorf("%s (split %v): err = %v, want errEventTooLarge", tc.name, split, err)
			}
		}
	}
}

func TestEventCappedBodyClosesTheBody(t *testing.T) {
	var closed bool
	if err := capped("", 1, &closed).Close(); err != nil {
		t.Fatal(err)
	}
	if !closed {
		t.Error("the body underneath is not closed")
	}
}
