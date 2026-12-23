package httpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"

	"go.vipengele.org/commons/execctx"
)

// maxRequestIDLen is the longest inbound X-Request-Id kept.
const maxRequestIDLen = 128

// requestIDKey returns the key of the Request ID property on the request's execution context node.
func requestIDKey() execctx.Key[string] { return execctx.NewKey[string]("request_id") }

// upstreamIDKey returns the key of the property holding the execution context ID the calling service
// sent in X-Upstream-Id, on the request's execution context node.
func upstreamIDKey() execctx.Key[string] { return execctx.NewKey[string]("upstream_id") }

// UpstreamServiceKey returns the key of the property holding the name the calling service sent in
// X-Upstream-Service, on the request's execution context node. The property is absent when the
// request carried no such name, or one that is not valid. The value is what the client sent: it is
// unauthenticated and any client, external ones included, can set it. It is a label for logs and
// must never decide access or identify the caller.
func UpstreamServiceKey() execctx.Key[string] { return execctx.NewKey[string]("upstream_service") }

// RequestID returns the ID of the request whose context is ctx, or "" when the request did not
// pass through a server built by Build.
func RequestID(ctx context.Context) string {
	id, _ := requestIDKey().Get(ctx)
	return id
}

// requestID returns middleware that gives every request an ID: the inbound X-Request-Id when the
// request carries exactly one that is well-formed, otherwise 32 hex digits from crypto/rand. A
// malformed value is replaced, never rejected. The ID is set on the response header and on the
// request header X-Request-Id, so a reader of either never sees a client value that is not
// well-formed, and held as the request_id property of the request's execution context node, for
// RequestID.
//
// The node is a unit of work: it continues the operation of a valid X-Correlation-Id and starts a
// new one otherwise, never taking the Correlation ID of the server's base context, which every
// request shares. A valid X-Upstream-Id becomes the node's Remote parent and its upstream_id
// property, and a valid X-Upstream-Service its upstream_service property. Each header is read
// independently of the others, and one that is malformed, empty or repeated is ignored, never
// rejected. All three are accepted from any client without authentication, so they are labels that
// never decide access. The node is closed when the handler returns or panics. Nothing in it can
// panic: reading crypto/rand never returns an error.
func requestID() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := ""
			if values := r.Header.Values("X-Request-Id"); len(values) == 1 && wellFormedRequestID(values[0]) {
				id = values[0]
			} else {
				id = newRequestID()
			}
			r.Header.Set("X-Request-Id", id)
			w.Header().Set("X-Request-Id", id)

			upstreamID := singleValue(r.Header, execctx.UpstreamIDHeader, execctx.ValidID)
			correlationID := singleValue(r.Header, execctx.CorrelationIDHeader, execctx.ValidID)
			ctx, done := execctx.ContinueFrom(r.Context(), upstreamID, correlationID)
			defer done()

			requestIDKey().Set(ctx, id)
			if upstreamID != "" {
				upstreamIDKey().Set(ctx, upstreamID)
			}
			if name := singleValue(r.Header, execctx.UpstreamServiceHeader, execctx.ValidServiceName); name != "" {
				UpstreamServiceKey().Set(ctx, name)
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// singleValue returns the value of the header name when h holds exactly one and valid accepts it,
// and "" otherwise.
func singleValue(h http.Header, name string, valid func(string) bool) string {
	if values := h.Values(name); len(values) == 1 && valid(values[0]) {
		return values[0]
	}
	return ""
}

// wellFormedRequestID reports whether id is 1 to maxRequestIDLen characters from [A-Za-z0-9._-].
func wellFormedRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDLen {
		return false
	}
	for i := range len(id) {
		switch c := id[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// newRequestID returns 32 hex digits from crypto/rand.
func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
