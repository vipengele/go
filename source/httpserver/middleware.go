package httpserver

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"strings"
	"time"

	"go.vipengele.org/commons/logging"
)

// Recover returns middleware that recovers a panic in the next handler. A panic with
// http.ErrAbortHandler is re-raised unchanged, so the server aborts the response silently. Any
// other panic is logged at Error level with the panic value, the stack, the method, the cleaned
// path and the request ID when the context holds one, and then answered: when nothing of the
// response has been sent, every header but X-Request-Id, Vary and those whose canonical name starts
// with "Access-Control-" is cleared, so the CORS headers set ahead of the handler keep the 500
// readable by a listed origin, and a 500 CodeInternal Rejection, whose Err is the panic value, goes
// to Reject; otherwise by panicking with http.ErrAbortHandler, since a response whose status is
// already sent cannot be corrected and must not look complete. The stack is never rendered. A nil
// logger logs to logging.Default().
func Recover(logger *logging.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = logging.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rw := &recoverWriter{ResponseWriter: w}
			defer func() {
				v := recover()
				if v == nil {
					return
				}
				if v == http.ErrAbortHandler {
					panic(v)
				}
				logger.ErrorContext(r.Context(), "http handler panic",
					slog.String("method", r.Method),
					slog.String("path", cleanPath(r.URL.Path)),
					slog.Any("panic", v),
					slog.String("stack", string(debug.Stack())),
				)
				if rw.written {
					panic(http.ErrAbortHandler)
				}
				h := w.Header()
				kept := make(http.Header)
				for name, values := range h {
					if name == "X-Request-Id" || name == "Vary" || strings.HasPrefix(name, "Access-Control-") {
						kept[name] = values
					}
				}
				clear(h)
				maps.Copy(h, kept)
				Reject(w, r, &Rejection{
					Status:  http.StatusInternalServerError,
					Code:    CodeInternal,
					Message: "internal server error",
					Err:     panicError(v),
				})
			}()
			next.ServeHTTP(rw, r)
		})
	}
}

// panicError returns the panic value v as an error: v itself when it is one.
func panicError(v any) error {
	if err, ok := v.(error); ok {
		return err
	}
	return fmt.Errorf("panic: %v", v)
}

// isFinal reports whether code ends the header phase of a response. An informational 1xx status
// other than 101 Switching Protocols is sent ahead of the final one and leaves it open.
func isFinal(code int) bool {
	return code >= 200 || code == http.StatusSwitchingProtocols
}

// mayHaveFlushed reports whether a flush that returned err may have sent part of the response. An
// unsupported one is taken to have sent nothing. A writer that sends the status and is then refused the flush
// by the writer below it must therefore return an error whose ResponseBegun method returns true; the error may
// still match http.ErrNotSupported, for a handler that goes on without flushing.
func mayHaveFlushed(err error) bool {
	var begun interface{ ResponseBegun() bool }
	return errors.As(err, &begun) && begun.ResponseBegun() || !errors.Is(err, http.ErrNotSupported)
}

// recoverWriter records whether any of the response has been sent. A flush that may have sent some of
// it and a successful hijack count as sent; both go through the wrapper, so
// http.NewResponseController reaches them through it.
type recoverWriter struct {
	http.ResponseWriter
	written bool
}

func (w *recoverWriter) WriteHeader(code int) {
	w.ResponseWriter.WriteHeader(code) // panics on an invalid code, with nothing sent
	if isFinal(code) {
		w.written = true
	}
}

func (w *recoverWriter) Write(p []byte) (int, error) {
	w.written = true
	return w.ResponseWriter.Write(p)
}

func (w *recoverWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if mayHaveFlushed(err) {
		w.written = true
	}
	return err
}

func (w *recoverWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.written = true
	}
	return conn, rw, err
}

func (w *recoverWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Log returns middleware that logs one Info line per request once the next handler returns: the
// method, the cleaned path, the query when there is one, the status, the duration and the request
// ID when the context holds one. The status is 200 when the handler sets none, as the server sends
// it. No header is logged, so none can leak a credential such as the Authorization value; the
// request ID is logged from the context, where only a well-formed value is kept. A nil logger logs
// to logging.Default().
func Log(logger *logging.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = logging.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rw := &statusWriter{ResponseWriter: w}
			next.ServeHTTP(rw, r)
			status := rw.status
			if status == 0 {
				status = http.StatusOK
			}
			attrs := []slog.Attr{slog.String("method", r.Method), slog.String("path", cleanPath(r.URL.Path))}
			if r.URL.RawQuery != "" {
				attrs = append(attrs, slog.String("query", r.URL.RawQuery))
			}
			attrs = append(attrs, slog.Int("status", status), slog.Duration("duration", time.Since(start)))
			logger.LogAttrs(r.Context(), slog.LevelInfo, "http request", attrs...)
		})
	}
}

// statusWriter records the final status of a response; 0 means none has been sent.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.ResponseWriter.WriteHeader(code)
	if w.status == 0 && isFinal(code) {
		w.status = code
	}
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if w.status == 0 && mayHaveFlushed(err) {
		w.status = http.StatusOK
	}
	return err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// SecureHeaders returns middleware that sets "Cache-Control" to cacheControl and
// "X-Content-Type-Options: nosniff" on every response before calling the next handler, which may
// override either. An empty cacheControl sets no Cache-Control header, leaving it to the handler.
// A refusal answered by Reject carries "Cache-Control: no-store" whatever cacheControl is.
//
// The value also lands on successful authenticated responses, and SecureHeaders adds neither
// "private" nor "Vary: Authorization, Cookie". A value a shared cache may store lets it serve one
// user's response to another, so a server that authenticates keeps "no-store", uses a value
// containing "private", or passes "" and sets Cache-Control and Vary in its handlers.
func SecureHeaders(cacheControl string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cacheControl != "" {
				w.Header().Set("Cache-Control", cacheControl)
			}
			w.Header().Set("X-Content-Type-Options", "nosniff")
			next.ServeHTTP(w, r)
		})
	}
}

// AllowHosts returns middleware that rejects a request whose Host is not allowed with a 421
// CodeHostNotAllowed Rejection, answered by Reject, the defence against DNS rebinding. Allowed are
// "localhost", any IPv4 literal and any bracketed IPv6 literal ("[::1]"), each with any port or
// none, and the hosts listed. A listed entry without a port ("example.com") matches that name with
// any port or none; one with a port ("example.com:8443") matches only that port. Names compare
// case-insensitively. An entry that is not a name or name:port, such as an empty string or one
// with an empty port, matches nothing.
func AllowHosts(hosts ...string) func(http.Handler) http.Handler {
	type allowed struct {
		name string
		port string // empty matches any port
	}
	list := make([]allowed, 0, len(hosts))
	for _, h := range hosts {
		name, port, bracketed, ok := splitHost(h)
		if !ok || bracketed || (strings.Contains(h, ":") && port == "") {
			continue
		}
		list = append(list, allowed{name: strings.ToLower(name), port: port})
	}

	permitted := func(host string) bool {
		name, port, bracketed, ok := splitHost(host)
		if !ok {
			return false
		}
		if bracketed {
			addr, err := netip.ParseAddr(name)
			return err == nil && addr.Is6()
		}
		if addr, err := netip.ParseAddr(name); err == nil {
			return addr.Is4()
		}
		name = strings.ToLower(name)
		if name == "localhost" {
			return true
		}
		for _, a := range list {
			if a.name == name && (a.port == "" || a.port == port) {
				return true
			}
		}
		return false
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !permitted(r.Host) {
				Reject(w, r, &Rejection{
					Status:  http.StatusMisdirectedRequest,
					Code:    CodeHostNotAllowed,
					Message: "host is not served here",
				})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// splitHost splits a Host value into its host and port, the port empty when absent. bracketed
// reports a "[...]" host, returned without its brackets. ok is false for an empty host, a port
// that is not all digits, text after the closing bracket other than a port, and an unbracketed
// host holding more than one colon, as an IPv6 literal must be bracketed in a Host.
func splitHost(hostport string) (host, port string, bracketed, ok bool) {
	rest := hostport
	if strings.HasPrefix(rest, "[") {
		inner, after, found := strings.Cut(rest[1:], "]")
		if !found {
			return "", "", false, false
		}
		host, rest, bracketed = inner, after, true
		if rest != "" {
			if rest[0] != ':' {
				return "", "", false, false
			}
			port = rest[1:]
		}
	} else {
		switch strings.Count(rest, ":") {
		case 0:
			host = rest
		case 1:
			host, port, _ = strings.Cut(rest, ":")
		default:
			return "", "", false, false
		}
	}
	if host == "" || !isDigits(port) {
		return "", "", false, false
	}
	return host, port, bracketed, true
}

func isDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// AllowOrigins returns middleware that rejects a request whose Origin header is present and not
// listed with a 403 CodeOriginNotAllowed Rejection, answered by Reject. A request without an
// Origin header, as sent by a client that is not a browser, passes. Each entry is a serialised origin, "scheme://host[:port]", and matches
// an Origin equal to it with the scheme and host compared case-insensitively and the port
// exactly, so "https://example.com" and "https://example.com:443" are different entries. The
// opaque origin "null" never matches, even when listed. AllowOrigins writes no CORS header itself:
// without the CORS handling an allowed cross-origin request is served, and the browser withholds
// the response from the page.
func AllowOrigins(origins ...string) func(http.Handler) http.Handler {
	list := make([]string, 0, len(origins))
	for _, o := range origins {
		if o = strings.ToLower(o); o != "null" {
			list = append(list, o)
		}
	}

	permitted := func(origin string) bool {
		origin = strings.ToLower(origin)
		for _, o := range list {
			if o == origin {
				return true
			}
		}
		return false
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			values := r.Header.Values("Origin")
			if len(values) == 0 {
				next.ServeHTTP(w, r)
				return
			}
			if len(values) != 1 || !permitted(values[0]) {
				Reject(w, r, &Rejection{
					Status:  http.StatusForbidden,
					Code:    CodeOriginNotAllowed,
					Message: "origin is not allowed",
				})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// LimitBody returns middleware that limits the request body to n bytes with http.MaxBytesReader:
// a read past the limit fails with *http.MaxBytesError, which DecodeJSON answers as 413
// body_too_large and Handler answers as the same 413 when a handler returns it, and the server
// closes the connection after the response.
func LimitBody(n int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.MaxBytesHandler(next, n)
	}
}
