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

// UpstreamServiceKey returns the key of the property holding the name the calling service sent in
// X-Service-Name, on the request's execution context node. The property is absent when the request
// carried no such name, or one that is not valid. The value is what the client sent: it is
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
// The node is started with execctx.EntryRemote when the request carries exactly one
// X-Correlation-Id that is a valid execctx ID, so the caller's node is the parent of the request's,
// and with execctx.Entry otherwise. The upstream_service property holds the one X-Service-Name
// value that is a valid service name, independently of the ID. A malformed, empty or repeated
// correlation header is ignored, never rejected. X-Correlation-Id and X-Service-Name are accepted
// from any client without authentication, so a received ID only threads the request under the ID
// the caller claims. The node is closed when the handler returns or
// panics. Nothing in it can panic: reading crypto/rand never returns an error.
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

			remoteID := ""
			if values := r.Header.Values(execctx.IDHeader); len(values) == 1 && execctx.ValidID(values[0]) {
				remoteID = values[0]
			}
			var ctx context.Context
			var done func()
			if remoteID != "" {
				ctx, done = execctx.EntryRemote(r.Context(), remoteID)
			} else {
				ctx, done = execctx.Entry(r.Context())
			}
			defer done()

			requestIDKey().Set(ctx, id)
			if values := r.Header.Values(execctx.ServiceNameHeader); len(values) == 1 && execctx.ValidServiceName(values[0]) {
				UpstreamServiceKey().Set(ctx, values[0])
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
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
