package sigv4

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/httpclient"
)

const region = "us-east-1"

// documented returns the credentials of the worked examples in the S3 documentation.
func documented() Credentials {
	return Credentials{
		AccessKeyID:     "AKIAIOSFODNN7EXAMPLE",
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	}
}

func signingTime() time.Time {
	return time.Date(2013, time.May, 24, 0, 0, 0, 0, time.UTC)
}

func newRequest(t *testing.T, method, rawURL string, body string) *http.Request {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, rawURL, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}

	return req
}

func mustSign(t *testing.T, req *http.Request, creds Credentials, payloadHash string) {
	t.Helper()

	if err := Sign(req, creds, region, payloadHash, signingTime()); err != nil {
		t.Fatal(err)
	}
}

// The expected values are those of the S3 documentation, "Signature Calculations for the
// Authorization Header: Transferring Payload in a Single Chunk":
// https://docs.aws.amazon.com/AmazonS3/latest/developerguide/sig-v4-header-based-auth.html
func TestSignReproducesTheDocumentedExamples(t *testing.T) {
	const host = "https://examplebucket.s3.amazonaws.com"

	tests := []struct {
		name          string
		method        string
		url           string
		header        map[string]string
		body          string
		payloadHash   string
		canonicalHash string
		authorization string
	}{
		{
			name:          "GET object",
			method:        http.MethodGet,
			url:           host + "/test.txt",
			header:        map[string]string{"Range": "bytes=0-9"},
			payloadHash:   "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			canonicalHash: "7344ae5b7ee6c3e7e6b0fe0640412a37625d1fbfff95c48bbb2dc43964946972",
			authorization: "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request,SignedHeaders=host;range;x-amz-content-sha256;x-amz-date,Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41",
		},
		{
			name:   "PUT object",
			method: http.MethodPut,
			url:    host + "/test$file.text",
			header: map[string]string{
				"Date":                "Fri, 24 May 2013 00:00:00 GMT",
				"X-Amz-Storage-Class": "REDUCED_REDUNDANCY",
			},
			body:          "Welcome to Amazon S3.",
			payloadHash:   "44ce7dd67c959e0d3524ffac1771dfbba87d2b6b4b4e99e42034a8b803f8b072",
			canonicalHash: "9e0e90d9c76de8fa5b200d8c849cd5b8dc7a3be3951ddb7f6a76b4158342019d",
			authorization: "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request,SignedHeaders=date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class,Signature=98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd",
		},
		{
			name:          "GET bucket lifecycle",
			method:        http.MethodGet,
			url:           host + "?lifecycle",
			payloadHash:   "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			canonicalHash: "9766c798316ff2757b517bc739a67f6213b4ab36dd5da2f94eaebf79c77395ca",
			authorization: "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request,SignedHeaders=host;x-amz-content-sha256;x-amz-date,Signature=fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543",
		},
		{
			name:          "list objects",
			method:        http.MethodGet,
			url:           host + "/?prefix=J&max-keys=2",
			payloadHash:   "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			canonicalHash: "df57d21db20da04d7fa30298dd4488ba3a2b47ca3a489c74750e0f1e7df1b9b7",
			authorization: "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request,SignedHeaders=host;x-amz-content-sha256;x-amz-date,Signature=34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := PayloadHash([]byte(tt.body)); got != tt.payloadHash {
				t.Fatalf("payload hash = %s, want %s", got, tt.payloadHash)
			}

			req := newRequest(t, tt.method, tt.url, tt.body)
			for key, value := range tt.header {
				req.Header.Set(key, value)
			}

			mustSign(t, req, documented(), tt.payloadHash)

			got := req.Header.Get("Authorization")
			if got != tt.authorization {
				t.Errorf("Authorization = %s\nwant %s", got, tt.authorization)
			}

			_, list, _ := strings.Cut(got, "SignedHeaders=")
			list, _, _ = strings.Cut(list, ",")

			canonical := canonicalRequest(req, req.URL.Host, req.URL.RawQuery, strings.Split(list, ";"), tt.payloadHash)
			if hash := PayloadHash([]byte(canonical)); hash != tt.canonicalHash {
				t.Errorf("canonical request hash = %s, want %s\n%s", hash, tt.canonicalHash, canonical)
			}

			if req.Header.Get("X-Amz-Date") != "20130524T000000Z" || req.Header.Get("X-Amz-Content-Sha256") != tt.payloadHash {
				t.Errorf("headers = %v", req.Header)
			}

			if err := Verify(req, documented(), region); err != nil {
				t.Errorf("Verify: %v", err)
			}
		})
	}
}

func TestEmptyPayloadHashIsTheHashOfNothing(t *testing.T) {
	if got := PayloadHash(nil); got != EmptyPayloadHash {
		t.Errorf("PayloadHash(nil) = %s, want %s", got, EmptyPayloadHash)
	}
}

// received is what the server saw of a request.
type received struct {
	target string
	path   string
	err    error
}

// newVerifyingServer returns a server that verifies each request against creds and reports it.
func newVerifyingServer(t *testing.T, creds Credentials) (string, <-chan received) {
	t.Helper()

	seen := make(chan received, 1)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen <- received{target: r.RequestURI, path: r.URL.Path, err: Verify(r, creds, region)}
	}))
	t.Cleanup(server.Close)

	return server.URL, seen
}

// newSigningClient returns an httpclient.Client that signs each request in a Filter, on a clone, and
// sends headers of its own.
func newSigningClient(t *testing.T, creds Credentials) *httpclient.Client {
	t.Helper()

	client, err := httpclient.New(
		httpclient.WithHeader("User-Agent", "sigv4-test"),
		httpclient.WithFilter(httpclient.NewFilter("sigv4", httpclient.OrderAttempt,
			func(next httpclient.Transport) httpclient.Transport {
				return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
					signed := req.Clone(req.Context())
					if err := Sign(signed, creds, region, EmptyPayloadHash, signingTime()); err != nil {
						return nil, err
					}

					// A header set after signing is outside the signature.
					signed.Header.Set("Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")

					return next.RoundTrip(signed)
				})
			})),
	)
	if err != nil {
		t.Fatal(err)
	}

	return client
}

func TestThePathSentIsThePathSigned(t *testing.T) {
	tests := []struct {
		name string
		path string
		want string
	}{
		{"plain", "/bucket/policy.json", "/bucket/policy.json"},
		{"slash kept", "/bucket/a/b/c", "/bucket/a/b/c"},
		{"empty segments", "/bucket/a//b/", "/bucket/a//b/"},
		{"leading empty segment", "//a", "//a"},
		{"dot segments", "/bucket/./a/../b", "/bucket/./a/../b"},
		{"space", "/bucket/my file.json", "/bucket/my%20file.json"},
		{"plus", "/bucket/a+b", "/bucket/a%2Bb"},
		{"non-ASCII", "/bucket/políticas/日本.json", "/bucket/pol%C3%ADticas/%E6%97%A5%E6%9C%AC.json"},
		{"invalid UTF-8", "/bucket/\xff", "/bucket/%FF"},
		{"percent", "/bucket/100%25", "/bucket/100%2525"},
		{"unreserved", "/bucket/A-Za-z0-9-._~", "/bucket/A-Za-z0-9-._~"},
		{"reserved", "/bucket/!*'();:@&=+$,?#[]", "/bucket/%21%2A%27%28%29%3B%3A%40%26%3D%2B%24%2C%3F%23%5B%5D"},
	}

	creds := documented()
	base, seen := newVerifyingServer(t, creds)
	host := strings.TrimPrefix(base, "http://")

	clients := map[string]func(*testing.T, *url.URL) (*http.Response, error){
		"net/http": func(t *testing.T, u *url.URL) (*http.Response, error) {
			t.Helper()

			req := (&http.Request{Method: http.MethodGet, URL: u}).WithContext(t.Context())
			mustSign(t, req, creds, EmptyPayloadHash)

			return http.DefaultClient.Do(req)
		},
		"httpclient": func(t *testing.T, u *url.URL) (*http.Response, error) {
			t.Helper()

			return newSigningClient(t, creds).Get(u.String()).Response(t.Context())
		},
	}

	for clientName, send := range clients {
		for _, tt := range tests {
			t.Run(clientName+"/"+tt.name, func(t *testing.T) {
				resp, err := send(t, &url.URL{Scheme: "http", Host: host, Path: tt.path})
				if err != nil {
					t.Fatal(err)
				}

				_ = resp.Body.Close()

				got := <-seen
				if got.target != tt.want || got.path != tt.path {
					t.Errorf("server received %q (path %q), want %q (path %q)", got.target, got.path, tt.want, tt.path)
				}

				if got.err != nil {
					t.Errorf("Verify: %v", got.err)
				}
			})
		}
	}
}

func TestTheQuerySentIsTheQuerySigned(t *testing.T) {
	creds := documented()
	base, seen := newVerifyingServer(t, creds)

	resp, err := newSigningClient(t, creds).Get(base+"/bucket").
		Query("prefix", "a b/ç+").
		Query("list-type", "2").
		Query("continuation-token", "1/x==").
		Response(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	got := <-seen
	if want := "/bucket?continuation-token=1%2Fx%3D%3D&list-type=2&prefix=a%20b%2F%C3%A7%2B"; got.target != want {
		t.Errorf("server received %q, want %q", got.target, want)
	}

	if got.err != nil {
		t.Errorf("Verify: %v", got.err)
	}
}

func TestCanonicalQuery(t *testing.T) {
	tests := []struct{ name, raw, want string }{
		{"empty", "", ""},
		{"key without a value", "lifecycle", "lifecycle="},
		{"sorted by key, then value", "b=1&a=2&a=1", "a=1&a=2&b=1"},
		{"a key sorts before its extension", "a-b=1&a=2", "a=2&a-b=1"},
		{"sorted by encoded key", "a=1&%C3%A7=2&_=3", "%C3%A7=2&_=3&a=1"},
		{"space and slash", "prefix=a+b%20c/d", "prefix=a%20b%20c%2Fd"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := canonicalQuery(tt.raw)
			if err != nil || got != tt.want {
				t.Errorf("canonicalQuery(%q) = %q, %v, want %q", tt.raw, got, err, tt.want)
			}
		})
	}
}

func TestCanonicalQueryOfAMalformedQueryIsEmpty(t *testing.T) {
	if got, err := canonicalQuery("a=1&b=%zz"); err == nil || got != "" {
		t.Errorf("canonicalQuery = %q, %v, want an error and no query", got, err)
	}
}

// net/http sends no line for a header without values, so listing one as signed names a header the
// server does not receive.
func TestSignLeavesOutAHeaderWithoutValues(t *testing.T) {
	req := newRequest(t, http.MethodGet, "https://s3.example.com/bucket/key", "")
	req.Header["Content-Type"] = nil
	mustSign(t, req, documented(), EmptyPayloadHash)

	if got := req.Header.Get("Authorization"); !strings.Contains(got, "SignedHeaders=host;x-amz-content-sha256;x-amz-date,") {
		t.Errorf("Authorization = %s", got)
	}
}

func TestCanonicalValue(t *testing.T) {
	if got := canonicalValue(" \ta   b  c d "); got != "a b c d" {
		t.Errorf("canonicalValue = %q", got)
	}
}

func TestSignAndVerifyEachMethod(t *testing.T) {
	creds := documented()
	base, seen := newVerifyingServer(t, creds)

	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			body := ""
			if method == http.MethodPut {
				body = "content"
			}

			req := newRequest(t, method, base+"/bucket/key", body)
			req.Header.Set("Content-Type", "text/plain;  charset=utf-8")
			req.Header.Add("X-Amz-Meta-Owner", "a")
			req.Header.Add("X-Amz-Meta-Owner", " b  c ")
			mustSign(t, req, creds, PayloadHash([]byte(body)))

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}

			_ = resp.Body.Close()

			if got := <-seen; got.err != nil {
				t.Errorf("Verify: %v", got.err)
			}
		})
	}
}

func TestSessionTokenIsSentAndSigned(t *testing.T) {
	temporary := documented()
	temporary.SessionToken = "session/token+value=="

	req := newRequest(t, http.MethodGet, "https://bucket.example.com/key", "")
	mustSign(t, req, temporary, EmptyPayloadHash)

	if got := req.Header.Get("X-Amz-Security-Token"); got != temporary.SessionToken {
		t.Errorf("X-Amz-Security-Token = %q", got)
	}

	if !strings.Contains(req.Header.Get("Authorization"), "SignedHeaders=host;x-amz-content-sha256;x-amz-date;x-amz-security-token,") {
		t.Errorf("Authorization = %s", req.Header.Get("Authorization"))
	}

	if err := Verify(req, temporary, region); err != nil {
		t.Errorf("Verify: %v", err)
	}

	if err := Verify(req, documented(), region); err == nil {
		t.Error("Verify accepted a session token the credentials do not have")
	}

	// Signing again without a token leaves no trace of the first signature.
	mustSign(t, req, documented(), EmptyPayloadHash)

	if req.Header.Values("X-Amz-Security-Token") != nil {
		t.Error("the session token of the first signature is still set")
	}

	if err := Verify(req, documented(), region); err != nil {
		t.Errorf("Verify after signing again: %v", err)
	}
}

func TestVerifyRefusesWhatWasNotSigned(t *testing.T) {
	replaceAuthorization := func(old, replacement string) func(*http.Request) {
		return func(r *http.Request) {
			r.Header.Set("Authorization", strings.Replace(r.Header.Get("Authorization"), old, replacement, 1))
		}
	}

	tests := map[string]func(*http.Request){
		"method":               func(r *http.Request) { r.Method = http.MethodDelete },
		"path":                 func(r *http.Request) { r.URL.Path = "/bucket/other" },
		"query":                func(r *http.Request) { r.URL.RawQuery = "prefix=b" },
		"malformed query":      func(r *http.Request) { r.URL.RawQuery = "%zz" },
		"host":                 func(r *http.Request) { r.Host = "other.example.com" },
		"range":                func(r *http.Request) { r.Header.Set("Range", "bytes=0-1") },
		"payload hash":         func(r *http.Request) { r.Header.Set("X-Amz-Content-Sha256", PayloadHash([]byte("x"))) },
		"time":                 func(r *http.Request) { r.Header.Set("X-Amz-Date", "20130524T000001Z") },
		"date":                 func(r *http.Request) { r.Header.Set("X-Amz-Date", "20130525T000000Z") },
		"no time":              func(r *http.Request) { r.Header.Del("X-Amz-Date") },
		"added x-amz header":   func(r *http.Request) { r.Header.Set("X-Amz-Acl", "public-read") },
		"added session token":  func(r *http.Request) { r.Header.Set("X-Amz-Security-Token", "t") },
		"no authorization":     func(r *http.Request) { r.Header.Del("Authorization") },
		"other scheme":         func(r *http.Request) { r.Header.Set("Authorization", "Bearer x") },
		"empty authorization":  func(r *http.Request) { r.Header.Set("Authorization", "AWS4-HMAC-SHA256 ") },
		"access key":           replaceAuthorization("AKIA", "AKIB"),
		"region":               replaceAuthorization("us-east-1", "eu-west-1"),
		"host not signed":      replaceAuthorization("host;", ""),
		"headers out of order": replaceAuthorization("host;range", "range;host"),
		"malformed signature":  replaceAuthorization("Signature=", "Signature=zz"),
		"truncated signature":  func(r *http.Request) { a := r.Header.Get("Authorization"); r.Header.Set("Authorization", a[:len(a)-2]) },
		"no signature":         replaceAuthorization("Signature=", "Other="),
	}

	for name, tamper := range tests {
		t.Run(name, func(t *testing.T) {
			req := newRequest(t, http.MethodGet, "https://s3.example.com/bucket/key?prefix=a", "")
			req.Header.Set("Range", "bytes=0-9")
			mustSign(t, req, documented(), EmptyPayloadHash)

			authorization := req.Header.Get("Authorization")
			_, sig, _ := strings.Cut(authorization, "Signature=")

			tamper(req)

			err := Verify(req, documented(), region)
			if err == nil {
				t.Fatal("Verify accepted the request")
			}

			for _, secret := range []string{documented().SecretAccessKey, sig} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("the error holds a secret: %v", err)
				}
			}
		})
	}

	t.Run("secret", func(t *testing.T) {
		req := newRequest(t, http.MethodGet, "https://s3.example.com/bucket/key", "")
		mustSign(t, req, documented(), EmptyPayloadHash)

		other := documented()
		other.SecretAccessKey = "other"

		if err := Verify(req, other, region); err == nil {
			t.Error("Verify accepted a signature by another secret")
		}
	})
}

func TestSignRefusesAnAmbiguousRequest(t *testing.T) {
	tests := map[string]func(*http.Request){
		"another host":    func(r *http.Request) { r.Host = "other.example.com" },
		"malformed query": func(r *http.Request) { r.URL.RawQuery = "a=%zz" },
	}

	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			req := newRequest(t, http.MethodGet, "https://s3.example.com/bucket/key", "")
			change(req)

			if err := Sign(req, documented(), region, EmptyPayloadHash, signingTime()); err == nil {
				t.Error("Sign accepted the request")
			}

			if req.Header.Get("Authorization") != "" {
				t.Error("a refused request carries a signature")
			}
		})
	}
}

func TestSignUsesUTC(t *testing.T) {
	req := newRequest(t, http.MethodGet, "https://s3.example.com/bucket/key", "")
	at := signingTime().In(time.FixedZone("west", -5*60*60))

	if err := Sign(req, documented(), region, EmptyPayloadHash, at); err != nil {
		t.Fatal(err)
	}

	if got := req.Header.Get("X-Amz-Date"); got != "20130524T000000Z" {
		t.Errorf("X-Amz-Date = %s", got)
	}
}

func TestCredentialsAreNeverFormatted(t *testing.T) {
	creds := documented()
	creds.SessionToken = "session-token"

	texts := []string{fmt.Sprint(creds), fmt.Sprint(&creds)}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		texts = append(texts, fmt.Sprintf(verb, creds), fmt.Sprintf(verb, struct{ C Credentials }{creds}))
	}

	encoded, err := json.Marshal(creds)
	if err != nil {
		t.Fatal(err)
	}

	for _, text := range append(texts, string(encoded)) {
		for _, secret := range []string{creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken} {
			if strings.Contains(text, secret) || strings.Contains(text, fmt.Sprintf("%x", secret)) {
				t.Errorf("%q holds a credential", text)
			}
		}
	}
}
