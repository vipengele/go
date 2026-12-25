package openapi

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
)

// pathTemplate is a path of a document, such as /pets/{id}.
type pathTemplate struct {
	path  string   // as the document writes it
	shape string   // path with each parameter written {}, equal for paths that match the same requests
	names []string // the parameters, in order
}

// parseTemplate refuses the parameter forms the router reads as a pattern or a wildcard, {name:pattern}
// and {name*}, and literal text that is not escaped as a request path carries it.
func parseTemplate(path string) (pathTemplate, error) {
	template := pathTemplate{path: path}
	rest := path
	for {
		literal, after, found := strings.Cut(rest, "{")
		if strings.Contains(literal, "}") {
			return pathTemplate{}, fmt.Errorf("path %s has unbalanced braces", path)
		}
		if escaped := escapeLiteral(literal); escaped != literal {
			return pathTemplate{}, fmt.Errorf("path %s has the literal text %q, which a request path carries as %q", path, literal, escaped)
		}
		template.shape += literal
		if !found {
			return template, nil
		}
		name, tail, closed := strings.Cut(after, "}")
		switch {
		case !closed || strings.Contains(name, "{"):
			return pathTemplate{}, fmt.Errorf("path %s has unbalanced braces", path)
		case name == "" || strings.Contains(name, ":") || strings.HasSuffix(name, "*"):
			return pathTemplate{}, fmt.Errorf("path %s has the unsupported parameter {%s}", path, name)
		case slices.Contains(template.names, name):
			return pathTemplate{}, fmt.Errorf("path %s has the parameter {%s} twice", path, name)
		}
		template.shape += "{}"
		template.names = append(template.names, name)
		rest = tail
	}
}

// escapeLiteral escapes the bytes of literal that match never sees unescaped, and keeps the escapes
// already written. Other text matches no request.
func escapeLiteral(literal string) string {
	var escaped strings.Builder
	for i := range len(literal) {
		c := literal[i : i+1]
		if c == "%" {
			if _, err := url.PathUnescape(literal[i:min(i+3, len(literal))]); err == nil {
				escaped.WriteString(c)
				continue
			}
		}
		if (&url.URL{Path: c, RawPath: c}).EscapedPath() != c {
			c = fmt.Sprintf("%%%02X", literal[i])
		}
		escaped.WriteString(c)
	}
	return escaped.String()
}

// matcher finds the operation of a request. It is the only judge of that: what decides whether a
// request skips authentication and what serves it both ask match.
type matcher struct {
	routes []route // in order of precedence
}

// route holds the operations of every path of one shape, whichever documents declare them.
type route struct {
	router     routers.Router
	prefix     string                // the literal text before the first parameter
	slashes    int                   // in the path
	operations map[string]*operation // by method
	methods    []string              // sorted
}

// matched is what a matcher finds for a request.
type matched struct {
	// operation is nil when no operation is declared for the method and path.
	operation *operation
	// params holds the path parameters of operation by name, percent-encoded as sent. Each can be
	// decoded.
	params map[string]string
	// declared reports whether the path is declared, for whatever method.
	declared bool
	// allow lists the methods of a declared path.
	allow []string
}

// newMatcher takes operations that differ in method or shape. The order they come in has no effect.
func newMatcher(operations []*operation) (*matcher, error) {
	shapes := map[string]map[string]*operation{}
	for _, op := range operations {
		if shapes[op.template.shape] == nil {
			shapes[op.template.shape] = map[string]*operation{}
		}
		shapes[op.template.shape][op.method] = op
	}
	m := &matcher{}
	for _, shape := range slices.SortedFunc(maps.Keys(shapes), compareShapes) {
		router, err := newRouter(shape)
		if err != nil {
			return nil, fmt.Errorf("openapi: route %s: %w", shape, err)
		}
		methods := shapes[shape]
		if get := methods[http.MethodGet]; get != nil && methods[http.MethodHead] == nil {
			methods[http.MethodHead] = get
		}
		prefix, _, _ := strings.Cut(shape, "{}")
		m.routes = append(m.routes, route{
			router: router, prefix: prefix, slashes: strings.Count(shape, "/"), operations: methods, methods: slices.Sorted(maps.Keys(methods)),
		})
	}
	return m, nil
}

// newRouter returns a router of one path, whose parameters are named by position. The library's own
// order of paths lets /{y}/b win over /a/{x}, so each shape has a router and matcher orders them. The
// router has no servers and one placeholder GET operation: it matches the path alone.
func newRouter(shape string) (routers.Router, error) {
	path := shape
	for i := range strings.Count(shape, "{}") {
		path = strings.Replace(path, "{}", "{"+strconv.Itoa(i)+"}", 1)
	}
	return gorillamux.NewRouter(&openapi3.T{
		Paths: openapi3.NewPaths(openapi3.WithPath(path, &openapi3.PathItem{Get: &openapi3.Operation{}})),
	})
}

// compareShapes orders shapes by precedence: at the first segment that differs, the one with more
// literal text goes first. Of two segments that match the same text, a wholly literal one always has
// more.
func compareShapes(a, b string) int {
	return slices.CompareFunc(strings.Split(a, "/"), strings.Split(b, "/"), func(a, b string) int {
		literal := func(segment string) int { return len(segment) - len("{}")*strings.Count(segment, "{}") }
		return cmp.Or(cmp.Compare(literal(b), literal(a)), cmp.Compare(a, b))
	})
}

// match selects the path by the escaped form of u, as the client sent it, and then the method within
// that path only. HEAD finds the GET operation where HEAD is not declared.
func (m *matcher) match(method string, u *url.URL) matched {
	request := &http.Request{Method: http.MethodGet, URL: u}
	path := u.EscapedPath()
	slashes := strings.Count(path, "/")
	for _, route := range m.routes {
		// The router reads the whole path, for callers without credentials too, so it is asked only where
		// it can match: no parameter holds a slash.
		if slashes != route.slashes || !strings.HasPrefix(path, route.prefix) {
			continue
		}
		_, values, err := route.router.FindRoute(request)
		if err != nil {
			continue // Every route has a GET operation, so only the path can fail to match.
		}
		for _, value := range values {
			// Literal text beside a parameter can split an escape: /{x}F matches /%2F with x "%2".
			if _, err := url.PathUnescape(value); err != nil {
				return matched{}
			}
		}
		result := matched{operation: route.operations[method], declared: true, allow: route.methods}
		if result.operation != nil {
			result.params = map[string]string{}
			for i, name := range result.operation.template.names {
				result.params[name] = values[strconv.Itoa(i)]
			}
		}
		return result
	}
	return matched{}
}
