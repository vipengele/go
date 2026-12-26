package openapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Cases are the mock cases of a set of documents, each checked against the operation it answers.
type Cases struct {
	operations []*operation                // in the order of the documents
	cases      map[*operation][]*readyCase // in the order they are read
	routes     map[string]*operation       // by operationKey
	named      map[string][]*operation     // by operationId
	checkers   map[*operation]*checker
	functions  map[*operation]Handler[any, any]
}

// readyCase is a case that passed the checks of its operation.
type readyCase struct {
	file        string
	line        int
	path, query map[string]expected // the named parameters, read as those of a Request
	body        *expected           // of the request; nil when the case names none
	response    *Response[any]      // its Body is nil or the bytes to send
}

// expected is a value a case names, with what compares it with that of a request. It is not changed once
// its case is loaded, since concurrent requests share the cases.
type expected struct {
	value   any
	digest  digest              // of a list of a query parameter, the order of its items does not count
	members map[string]expected // of an object, and nil for every other value
}

// expect returns value as a case names it. j remembers the digests of its lists and objects, so that
// each is hashed once, however deep it is.
func expect(j *judge, value any) expected {
	want := expected{value: value, digest: j.digest(value)}
	if object, ok := value.(map[string]any); ok {
		want.members = make(map[string]expected, len(object))
		for name, member := range object {
			want.members[name] = expect(j, member)
		}
	}
	return want
}

// LoadCases returns the mock cases of every .yaml and .yml file of files for the operations of the
// documents, leaving out every file and directory below the root whose name begins with a dot. A
// symbolic link to a directory is followed, and one met inside a linked directory is a problem. The
// error is a *ProblemsError listing every problem of the documents, or, when they have none, every
// problem of the cases.
func LoadCases(ctx context.Context, files fs.FS, documents ...[]byte) (*Cases, error) {
	operations, _, problems := load(ctx, documents)
	checkers, invalid := compile(operations)
	if problems = append(problems, invalid...); len(problems) > 0 {
		return nil, &ProblemsError{Problems: problems}
	}

	read, problems := readCases(files)
	l := &caseLoader{
		problems: problems,
		result: &Cases{
			operations: operations, cases: map[*operation][]*readyCase{}, routes: map[string]*operation{},
			named: map[string][]*operation{}, checkers: checkers, functions: map[*operation]Handler[any, any]{},
		},
	}
	for _, op := range operations {
		l.result.routes[operationKey(op.method, op.template.path)] = op
		if id := op.spec.OperationID; id != "" {
			l.result.named[id] = append(l.result.named[id], op)
		}
	}
	for _, c := range read {
		l.add(c)
	}
	if len(l.problems) > 0 {
		return nil, &ProblemsError{Problems: l.problems}
	}
	return l.result, nil
}

// caseLoader checks the cases against the operations they name.
type caseLoader struct {
	result   *Cases
	problems []Problem
}

func (l *caseLoader) report(kind ProblemKind, c *mockCase, line int, format string, args ...any) {
	l.problems = append(l.problems, caseProblem(kind, c.file, line, fmt.Sprintf(format, args...)))
}

// add checks c and keeps it for its operation.
func (l *caseLoader) add(c *mockCase) {
	found := l.result.named[c.operation]
	switch {
	case len(found) == 0:
		l.report(ProblemUnknownOperation, c, c.operationLine, "no document declares the operation %q", c.operation)
		return
	case len(found) > 1:
		l.report(ProblemSharedOperationID, c, c.operationLine, "documents %d and %d both declare the operationId %q",
			found[0].document, found[1].document, c.operation)
		return
	}
	op := found[0]
	checker := l.result.checkers[op]
	before := len(l.problems)
	ready := &readyCase{file: c.file, line: c.line}
	path, query := l.parameters(checker, c, "path", c.path), l.parameters(checker, c, "query", c.query)
	l.body(checker, c)
	// The values of a request that has a problem are not all read, so they are compared with none.
	if len(l.problems) == before {
		ready.expect(path, query, c.body)
		for _, other := range l.result.cases[op] {
			if sameRequest(ready, other) {
				l.report(ProblemDuplicateCase, c, c.line, "the case names the same values as the case at %s:%d",
					other.file, other.line)
				break
			}
		}
		l.result.cases[op] = append(l.result.cases[op], ready)
	}
	ready.response = l.response(op, c)
}

// expect keeps the values the case names.
func (c *readyCase) expect(path, query map[string]any, body caseBody) {
	j := &judge{digests: map[uintptr]digest{}}
	c.path, c.query = make(map[string]expected, len(path)), make(map[string]expected, len(query))
	for name, value := range path {
		c.path[name] = expect(j, value)
	}
	for name, value := range query {
		want := expect(j, value)
		if list, ok := value.([]any); ok {
			want.digest = j.unordered(list)
		}
		c.query[name] = want
	}
	if body.present {
		c.body = new(expect(j, body.value))
	}
}

// parameters returns the values a case names for the parameters in one place, read as those of a
// request are.
func (l *caseLoader) parameters(checker *checker, c *mockCase, in string, named []caseParameter) map[string]any {
	values := map[string]any{}
	for _, n := range named {
		fail := func(message string) {
			l.report(ProblemInvalidCaseParameter, c, n.line, "the %s parameter %s %s", in, n.name, message)
		}
		at := slices.IndexFunc(checker.params, func(p *parameter) bool { return p.in == in && p.name == n.name })
		if at < 0 {
			fail("is not declared by the operation")
			continue
		}
		p := checker.params[at]
		switch {
		// A request without a value of a parameter lacks it, and an empty text is one item, so no
		// request holds an empty list.
		case len(n.items) == 0:
			fail("is an empty list, which no request holds")
		case !p.array && len(n.items) > 1:
			fail("takes one value")
		// A path parameter matches at least one character. An array of two empty items is a comma.
		case in == "path" && len(n.items) == 1 && n.items[0] == "":
			fail("is empty, which no request holds")
		default:
			value, messages := p.read(n.items)
			for _, message := range messages {
				fail(message)
			}
			values[n.name] = value
		}
	}
	return values
}

// sameRequest reports whether two cases of one operation name the same values.
func sameRequest(a, b *readyCase) bool {
	same := func(x, y expected) bool { return x.digest == y.digest }
	return maps.EqualFunc(a.path, b.path, same) && maps.EqualFunc(a.query, b.query, same) &&
		(a.body == nil) == (b.body == nil) && (a.body == nil || same(*a.body, *b.body))
}

// unordered returns the same for two lists that hold equal items equally often, in any order.
func (j *judge) unordered(list []any) digest {
	items := make([]digest, len(list))
	for i, item := range list {
		items[i] = j.digest(item)
	}
	slices.SortFunc(items, func(a, b digest) int { return bytes.Compare(a[:], b[:]) })
	hash := sha256.New()
	for _, item := range items {
		hash.Write(item[:])
	}
	return digest(hash.Sum(nil))
}

// comparer compares the values of one request with those cases name, hashing each list and object of the
// request once however many cases there are. It knows them by their identities, which are addresses, so
// it does not outlive the request.
type comparer struct {
	judge     judge
	unordered map[string]digest // of the lists of query parameters, by name
}

func newComparer() *comparer {
	return &comparer{judge: judge{digests: map[uintptr]digest{}}, unordered: map[string]digest{}}
}

// equal reports whether got is equal to want as JSON, 1 and 1.0 being equal. Numbers are compared without
// expanding their exponents; two whose exponents are outside int can count as equal. A difference of
// kind or length is told without hashing, as is one of strings, which can be long. A member that is a
// number written with more than maxNumberLength characters equals none, and is not hashed: a case names no
// such number, and a request whose body the server does not check can hold one of any length. One inside a
// list is compared by its value, since a list is hashed once for all cases.
func (c *comparer) equal(got any, want expected) bool {
	switch value := want.value.(type) {
	case nil:
		return got == nil
	case bool:
		other, ok := got.(bool)
		return ok && other == value
	case string:
		other, ok := got.(string)
		return ok && other == value
	case []any:
		if other, ok := got.([]any); !ok || len(other) != len(value) {
			return false
		}
	case map[string]any:
		if other, ok := got.(map[string]any); !ok || len(other) != len(value) {
			return false
		}
	default:
		switch got.(type) {
		case int64, float64, json.Number:
		default:
			return false
		}
		if number, ok := got.(json.Number); ok && len(number) > maxNumberLength {
			return false
		}
	}
	return c.judge.digest(got) == want.digest
}

// sameEntries is equal for the value of the query parameter name, the order of whose list does not matter.
func (c *comparer) sameEntries(name string, got any, want expected) bool {
	list, isList := got.([]any)
	wanted, wantsList := want.value.([]any)
	if !isList || !wantsList {
		return c.equal(got, want)
	}
	if len(list) != len(wanted) {
		return false
	}
	found, known := c.unordered[name]
	if !known {
		found = c.judge.unordered(list)
		c.unordered[name] = found
	}
	return found == want.digest
}

// dropped is a ResponseWriter that sends nothing.
type dropped struct{ header http.Header }

func (d dropped) Header() http.Header         { return d.header }
func (d dropped) Write(b []byte) (int, error) { return len(b), nil }
func (d dropped) WriteHeader(int)             {}

// refusalOf returns why the server would not send res, whose body is nil or bytes, in answer to a request
// of method. It is nil when the server would send it.
func (c *checker) refusalOf(method string, res *Response[any]) error {
	out := c.response(dropped{http.Header{}}, &http.Request{Method: method})
	_ = res.write(out) // the body is bytes, which are not encoded
	return out.finish()
}

// response returns the response of c as it is served, and reports why the server would not send it.
func (l *caseLoader) response(op *operation, c *mockCase) *Response[any] {
	answer := c.response
	fail := func(line int, format string, args ...any) {
		l.report(ProblemInvalidCaseResponse, c, line, format, args...)
	}
	// net/http panics on a status of more than three digits, and one below 200 does not end a response,
	// save for 101.
	if answer.status > 999 || answer.status < 200 && answer.status != http.StatusSwitchingProtocols {
		fail(answer.statusLine, "%d is not the status of a response", answer.status)
		return nil
	}

	checker := l.result.checkers[op]
	content, _ := declaredFor(checker.answer, answer.status)
	bodyless := answer.status == http.StatusNoContent || answer.status == http.StatusNotModified
	if answer.header.Get("Content-Type") == "" && len(content) > 0 && (answer.body.present || !bodyless) {
		mediaTypes := slices.Sorted(maps.Keys(content))
		chosen := "application/json"
		if len(mediaTypes) == 1 {
			chosen = mediaTypes[0]
		}
		if _, declared := content[chosen]; !declared || strings.Contains(chosen, "*") {
			fail(answer.headerLine, "the case has to name a Content-Type: the %d response declares %s",
				answer.status, strings.Join(mediaTypes, ", "))
			return nil
		}
		answer.header.Set("Content-Type", chosen)
	}
	mediaType, _, err := mime.ParseMediaType(answer.header.Get("Content-Type"))
	if err != nil {
		mediaType = ""
	}

	result := &Response[any]{Status: answer.status, Header: answer.header}
	var data []byte
	if answer.body.present {
		text, isText := answer.body.value.(string)
		switch {
		case mediaType == "" || isJSON(mediaType):
			data = encodeBody(answer.body.value)
		case isText:
			data = []byte(text)
		default:
			fail(answer.body.line, "the body of the type %s has to be text", mediaType)
			return nil
		}
		result.Body = data
	}

	var refused *refusal
	if !errors.As(checker.refusalOf(op.method, result), &refused) {
		return result
	}
	switch refused.keyword {
	case "status":
		fail(answer.statusLine, "the operation declares no %d response", answer.status)
	case "content type":
		fail(answer.headerLine, "the %d response does not declare the Content-Type %q",
			answer.status, answer.header.Get("Content-Type"))
	case "body":
		fail(answer.body.line, "the %d response takes no body", answer.status)
	case "json":
		fail(answer.line, "the %d response needs a body", answer.status)
	case "depth":
		fail(answer.body.line, "the body is nested too deeply")
	default:
		fail(answer.body.line, "the body is refused by its schema: %s",
			strings.Join(brokenPlaces(content[matchMedia(content, mediaType)], data), "; "))
	}
	return nil
}

// encodeBody returns a value of a case as JSON, its numbers and the characters of its texts as written.
func encodeBody(value any) []byte {
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value) // a value of a case is decoded JSON, which always encodes
	return bytes.TrimSuffix(data.Bytes(), []byte("\n"))
}

// brokenPlaces lists what is wrong at each place of a JSON body that schema refuses.
func brokenPlaces(schema *jsonschema.Schema, data []byte) []string {
	value, _ := decodeBody(data) // the response check has decoded it
	found := map[string]bool{}
	check(schema, value, func(location []string, failures iter.Seq[failure]) {
		for f := range failures {
			at := location
			if f.property != nil {
				at = append(slices.Clip(location), *f.property)
			}
			found[strings.TrimPrefix(pointerOf(at)+" "+f.text(), " ")] = true
		}
	})
	return slices.Sorted(maps.Keys(found))
}
