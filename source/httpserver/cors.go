package httpserver

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// CORSOptions configures the CORS handling Builder.CORS turns on. The origins it answers are the
// Builder's AllowedOrigins, the same list AllowOrigins enforces.
//
// Methods are the methods a preflight may be granted, compared exactly, as HTTP method names are
// case-sensitive. Headers are the request headers a preflight may be granted, compared
// case-insensitively. ExposeHeaders are the response headers a page may read beyond the
// CORS-safelisted ones. Credentials sends "Access-Control-Allow-Credentials: true". MaxAge is how
// long a browser may cache a preflight's answer, sent in whole seconds and only when that is at
// least one second.
type CORSOptions struct {
	Methods       []string
	Headers       []string
	ExposeHeaders []string
	Credentials   bool
	MaxAge        time.Duration
}

// clone returns a copy of o that shares no slice with it.
func (o CORSOptions) clone() CORSOptions {
	o.Methods = slices.Clone(o.Methods)
	o.Headers = slices.Clone(o.Headers)
	o.ExposeHeaders = slices.Clone(o.ExposeHeaders)
	return o
}

// validateCORS returns the error of a CORS configuration Build refuses: no allowed origin, no
// allowed method, or an origin of "*". A wildcard would grant every origin, and with credentials
// browsers refuse it outright, so the origin answered is always one listed by name.
func validateCORS(origins []string, opts CORSOptions) error {
	if len(origins) == 0 {
		return errors.New("httpserver: cors needs at least one allowed origin")
	}
	if len(opts.Methods) == 0 {
		return errors.New("httpserver: cors needs at least one allowed method")
	}
	if slices.Contains(origins, "*") {
		return errors.New(`httpserver: cors does not accept the allowed origin "*"`)
	}
	return nil
}

// cors returns middleware that answers CORS for the origins listed, matched as AllowOrigins
// matches them; "*" and "null" are never answered. It sits behind AllowOrigins, which refuses a
// request whose Origin is present and not listed, and ahead of RequireAuth.
//
// Every response it passes carries "Vary: Origin". A request without an Origin header passes on
// with nothing else set. A preflight, an OPTIONS request with an Origin and an
// Access-Control-Request-Method header, from a listed origin is answered 204 here and never
// reaches authentication, since a browser sends no credentials with it. The answer echoes the
// origin in Access-Control-Allow-Origin, sends Access-Control-Allow-Methods with the requested
// method only when Methods holds it, and Access-Control-Allow-Headers only when Headers holds
// every requested header, naming them as Headers spells them: a request asking for any header not
// listed is granted none, which fails the preflight as a partial grant would and discloses nothing
// of the list. It adds Access-Control-Allow-Credentials when Credentials is set, Access-Control-
// Max-Age when MaxAge is at least a second, and Vary on the two request headers that shape it.
//
// Any other request from a listed origin, an OPTIONS without Access-Control-Request-Method
// included, gets Access-Control-Allow-Origin, Access-Control-Allow-Credentials when asked and
// Access-Control-Expose-Headers when ExposeHeaders is not empty, and goes on to the next handler,
// so a refusal it raises, a 401 say, is readable by the page.
func cors(origins []string, opts CORSOptions) func(http.Handler) http.Handler {
	list := make([]string, 0, len(origins))
	for _, o := range origins {
		if o = strings.ToLower(o); o != "null" && o != "*" {
			list = append(list, o)
		}
	}
	opts = opts.clone()
	maxAge := ""
	if secs := int64(opts.MaxAge / time.Second); secs > 0 {
		maxAge = strconv.FormatInt(secs, 10)
	}
	expose := strings.Join(opts.ExposeHeaders, ", ")

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Add("Vary", "Origin")
			values := r.Header.Values("Origin")
			if len(values) != 1 || !slices.Contains(list, strings.ToLower(values[0])) {
				next.ServeHTTP(w, r)
				return
			}
			h.Set("Access-Control-Allow-Origin", values[0])
			if opts.Credentials {
				h.Set("Access-Control-Allow-Credentials", "true")
			}

			requested := r.Header.Values("Access-Control-Request-Method")
			if r.Method != http.MethodOptions || len(requested) == 0 {
				if expose != "" {
					h.Set("Access-Control-Expose-Headers", expose)
				}
				next.ServeHTTP(w, r)
				return
			}

			h.Add("Vary", "Access-Control-Request-Method")
			h.Add("Vary", "Access-Control-Request-Headers")
			if len(requested) == 1 && slices.Contains(opts.Methods, requested[0]) {
				h.Set("Access-Control-Allow-Methods", requested[0])
			}
			if granted, ok := grantHeaders(r.Header.Values("Access-Control-Request-Headers"), opts.Headers); ok && len(granted) > 0 {
				h.Set("Access-Control-Allow-Headers", strings.Join(granted, ", "))
			}
			if maxAge != "" {
				h.Set("Access-Control-Max-Age", maxAge)
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
}

// grantHeaders returns, spelled as allowed spells them, the header names of the comma-separated
// lists requested, empty names skipped, and true when allowed holds every one of them,
// case-insensitively. It returns false when any is not allowed.
func grantHeaders(requested, allowed []string) ([]string, bool) {
	var granted []string
	for _, line := range requested {
		for name := range strings.SplitSeq(line, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			i := slices.IndexFunc(allowed, func(a string) bool { return strings.EqualFold(a, name) })
			if i < 0 {
				return nil, false
			}
			granted = append(granted, allowed[i])
		}
	}
	return granted, true
}
