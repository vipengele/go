package openapi

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"go.vipengele.org/httpserver"
)

// codeNoMockCase is the code of the answer to a request that no mock case fits.
const codeNoMockCase httpserver.Code = "no_mock_case"

// Answer answers a request from the function Func gave its operation, and otherwise from the case that
// fits it: one whose every named value is in the request. Of those, the case naming the most values
// answers, and of equals the one read first. When none fits, and for an operation of a document that
// LoadCases was not given, the error is a 501 *httpserver.Rejection with the code "no_mock_case".
//
// An answer with status 200 to an operation declared as GET has an ETag where the document declares that
// header, and is a 304 where the If-None-Match of the request holds the tag and the document declares
// both.
//
// Answer is a Handler for CatchAll, and is safe for concurrent use. What it returns for a case is the
// caller's to change.
func (c *Cases) Answer(ctx context.Context, req *Request[any]) (*Response[any], error) {
	op := c.routes[operationKey(req.Operation.Method, req.Operation.Path)]
	if function := c.functions[op]; function != nil {
		res, err := function(ctx, req)
		if err != nil || res == nil {
			return res, err
		}
		return conditional(op, c.checkers[op], req, res)
	}
	var best *readyCase
	compare := newComparer()
	for _, candidate := range c.cases[op] {
		if (best == nil || candidate.specificity() > best.specificity()) && compare.fits(candidate, req) {
			best = candidate
		}
	}
	if best == nil {
		name := cmp.Or(req.Operation.ID, req.Operation.Method+" "+req.Operation.Path)
		return nil, &httpserver.Rejection{
			Status: http.StatusNotImplemented, Code: codeNoMockCase,
			Message: "no mock case of " + name + " fits the request",
		}
	}
	// A copy, since concurrent requests share the case.
	res := &Response[any]{Status: best.response.Status, Header: best.response.Header.Clone()}
	if data, ok := best.response.Body.([]byte); ok {
		res.Body = bytes.Clone(data)
	}
	return conditional(op, nil, req, res) // the response of a case is judged when it is loaded
}

// Func has handler answer the operation of operationID in place of its cases. It must not be called
// while Answer is serving.
func (c *Cases) Func(operationID string, handler Handler[any, any]) error {
	found := c.named[operationID]
	switch {
	case len(found) == 0:
		return fmt.Errorf("openapi: no document declares the operation %q", operationID)
	case len(found) > 1:
		return fmt.Errorf("openapi: documents %d and %d both declare the operationId %q",
			found[0].document, found[1].document, operationID)
	case handler == nil:
		return fmt.Errorf("openapi: the function of the operation %q is nil", operationID)
	case c.functions[found[0]] != nil:
		return errors.New("openapi: the operation " + operationID + " has a function already")
	}
	c.functions[found[0]] = handler
	return nil
}

// WithoutGeneral returns the operations that have neither a function nor a general case, which is one
// that names no value of a request, in the order of the documents.
func (c *Cases) WithoutGeneral() []*Declaration {
	general := func(ready *readyCase) bool { return ready.specificity() == 0 }
	var without []*Declaration
	for _, op := range c.operations {
		if c.functions[op] == nil && !slices.ContainsFunc(c.cases[op], general) {
			without = append(without, declarationOf(op))
		}
	}
	return without
}

// specificity returns the number of values the case names: each parameter, and each member of the body
// that holds no object.
func (c *readyCase) specificity() int {
	var members func(want expected) int
	members = func(want expected) int {
		if want.members == nil {
			return 1
		}
		count := 0
		for _, member := range want.members {
			count += members(member)
		}
		return count
	}
	count := len(c.path) + len(c.query)
	if c.body != nil {
		count += members(*c.body)
	}
	return count
}

// fits reports whether req has every value ready names.
func (c *comparer) fits(ready *readyCase, req *Request[any]) bool {
	for name, want := range ready.path {
		if got, present := req.Path[name]; !present || !c.equal(got, want) {
			return false
		}
	}
	for name, want := range ready.query {
		if got, present := req.Query[name]; !present || !c.sameEntries(name, got, want) {
			return false
		}
	}
	return ready.body == nil || c.includes(req.Body, *ready.body)
}

// includes reports whether got has what want names: of an object each of its members, at every depth,
// and any other value whole.
func (c *comparer) includes(got any, want expected) bool {
	if want.members == nil {
		return c.equal(got, want)
	}
	object, ok := got.(map[string]any)
	if !ok {
		return false
	}
	for name, value := range want.members {
		if member, present := object[name]; !present || !c.includes(member, value) {
			return false
		}
	}
	return true
}

// conditional returns res with the ETag the document asks of it, or the 304 that stands for it. It does
// not change res. A 304 stands only for a 200 that unjudged, when it is not nil, does not refuse.
func conditional(op *operation, unjudged *checker, req *Request[any], res *Response[any]) (*Response[any], error) {
	if op.method != http.MethodGet || cmp.Or(res.Status, http.StatusOK) != http.StatusOK {
		return res, nil
	}
	responses := op.spec.Responses.Map()
	full, declared := declaredFor(responses, http.StatusOK)
	if !declared {
		return res, nil
	}
	if _, named := lookupFold(full.Value.Headers, "ETag"); !named {
		return res, nil
	}

	data, contentType, err := res.encode()
	if err != nil {
		return nil, err
	}
	header := http.Header{}
	for name, values := range res.Header {
		header[name] = slices.Clone(values)
	}
	if _, set := lookupFold(header, "Content-Type"); contentType != "" && !set {
		header.Set("Content-Type", contentType)
	}
	values, set := lookupFold(header, "ETag")
	if !set {
		values = []string{fmt.Sprintf(`"%x"`, sha256.Sum256(data))}
		header.Set("ETag", values[0])
	}

	// The bytes the tag is of are those sent.
	body := res.Body
	if data != nil {
		body = data
	}
	whole := &Response[any]{Status: res.Status, Header: header, Body: body}

	if _, declared := declaredFor(responses, http.StatusNotModified); declared &&
		holdsTag(ifNoneMatch(req.Header), strings.Join(values, ", ")) {
		// The server judges only what it sends, and a 304 carries nothing of a body it would refuse, so
		// a refused 200 goes to the server whole.
		if unjudged != nil && unjudged.refusalOf(op.method, whole) != nil {
			return whole, nil
		}
		for name := range header {
			switch http.CanonicalHeaderKey(name) {
			case "Content-Type", "Content-Length", "Content-Encoding", "Content-Language", "Content-Range":
				delete(header, name)
			}
		}
		return &Response[any]{Status: http.StatusNotModified, Header: header}, nil
	}
	return whole, nil
}

// lookupFold returns what values holds under name, case not told apart.
func lookupFold[V any](values map[string]V, name string) (V, bool) {
	for key, value := range values {
		if strings.EqualFold(key, name) {
			return value, true
		}
	}
	var none V
	return none, false
}

// ifNoneMatch returns the If-None-Match among the header parameters of a request as one field value, or
// "". A schema of a list has it split at its commas, those within a tag too.
func ifNoneMatch(header map[string]any) string {
	value, present := lookupFold(header, "If-None-Match")
	if !present {
		return ""
	}
	list, ok := value.([]any)
	if !ok {
		return fmt.Sprint(value)
	}
	items := make([]string, len(list))
	for i, item := range list {
		items[i] = fmt.Sprint(item)
	}
	return strings.Join(items, ",")
}

// holdsTag reports whether the field value of an If-None-Match holds tag, by the weak comparison of RFC
// 9110. A malformed one holds none.
func holdsTag(field, tag string) bool {
	if strings.Trim(field, " \t") == "*" {
		return true
	}
	opaque := strings.TrimPrefix(tag, "W/")
	found := false
	for {
		if field = strings.TrimLeft(field, " \t,"); field == "" {
			return found
		}
		quoted, ok := strings.CutPrefix(strings.TrimPrefix(field, "W/"), `"`)
		if !ok {
			return false
		}
		inner, rest, closed := strings.Cut(quoted, `"`)
		if !closed || strings.ContainsFunc(inner, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return false
		}
		found = found || `"`+inner+`"` == opaque
		if field = strings.TrimLeft(rest, " \t"); field != "" && field[0] != ',' {
			return false
		}
	}
}
