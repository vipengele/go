package anthropic

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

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
