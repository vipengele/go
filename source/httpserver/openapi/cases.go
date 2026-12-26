package openapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Cases are the mock cases of a set of documents, each checked against the operation it answers.
type Cases struct {
	operations []*operation                // in the order of the documents
	cases      map[*operation][]*readyCase // in the order they are read
}

// readyCase is a case that passed the checks of its operation.
type readyCase struct {
	file        string
	line        int
	path, query map[string]any // the named parameters, read as those of a Request
	body        caseBody       // of the request
	response    *Response[any] // its Body is nil or the bytes to send
}

// LoadCases returns the mock cases of every .yaml and .yml file of files for the operations of the
// documents. The error is a *ProblemsError listing every problem of the documents, or, when they have
// none, every problem of the cases.
func LoadCases(ctx context.Context, files fs.FS, documents ...[]byte) (*Cases, error) {
	operations, _, problems := load(ctx, documents)
	checkers, invalid := compile(operations)
	if problems = append(problems, invalid...); len(problems) > 0 {
		return nil, &ProblemsError{Problems: problems}
	}

	read, problems := readCases(files)
	l := &caseLoader{
		checkers: checkers, named: map[string][]*operation{}, problems: problems,
		result: &Cases{operations: operations, cases: map[*operation][]*readyCase{}},
	}
	for _, op := range operations {
		if id := op.spec.OperationID; id != "" {
			l.named[id] = append(l.named[id], op)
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
	checkers map[*operation]*checker
	named    map[string][]*operation // by operationId
	result   *Cases
	problems []Problem
}

func (l *caseLoader) report(kind ProblemKind, c *mockCase, line int, format string, args ...any) {
	l.problems = append(l.problems, caseProblem(kind, c.file, line, fmt.Sprintf(format, args...)))
}

// add checks c and keeps it for its operation.
func (l *caseLoader) add(c *mockCase) {
	found := l.named[c.operation]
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
	checker := l.checkers[op]
	before := len(l.problems)
	ready := &readyCase{
		file: c.file, line: c.line, body: c.body,
		path: l.parameters(checker, c, "path", c.path), query: l.parameters(checker, c, "query", c.query),
	}
	l.body(checker, c)
	// The values of a request that has a problem are not all read, so they are compared with none.
	if len(l.problems) == before {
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
	return maps.EqualFunc(a.path, b.path, sameValue) && maps.EqualFunc(a.query, b.query, sameEntries) &&
		a.body.present == b.body.present && sameValue(a.body.value, b.body.value)
}

// sameValue reports whether two values are equal as JSON, 1 and 1.0 being equal. Numbers are compared
// without expanding their exponents; two whose exponents are outside int can count as equal.
func sameValue(a, b any) bool {
	var j judge
	return j.digest(a) == j.digest(b)
}

// sameEntries is sameValue for the value of a query parameter, the order of whose list does not matter.
func sameEntries(a, b any) bool {
	sorted := func(value any) any {
		list, ok := value.([]any)
		if !ok {
			return value
		}
		var j judge
		return slices.SortedFunc(slices.Values(list), func(x, y any) int {
			first, second := j.digest(x), j.digest(y)
			return bytes.Compare(first[:], second[:])
		})
	}
	return sameValue(sorted(a), sorted(b))
}

// dropped is a ResponseWriter that sends nothing.
type dropped struct{ header http.Header }

func (d dropped) Header() http.Header         { return d.header }
func (d dropped) Write(b []byte) (int, error) { return len(b), nil }
func (d dropped) WriteHeader(int)             {}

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

	checker := l.checkers[op]
	content := declaredContent(checker, answer.status)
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

	out := checker.response(dropped{http.Header{}}, &http.Request{Method: op.method})
	_ = result.write(out) // the body is bytes, which are not encoded
	var refused *refusal
	if !errors.As(out.finish(), &refused) {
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

// declaredContent returns the content of the response declared for status, found as the response check
// finds it, or nil.
func declaredContent(c *checker, status int) map[string]*jsonschema.Schema {
	for _, key := range []string{strconv.Itoa(status), strconv.Itoa(status/100) + "XX", "default"} {
		if content, declared := c.answer[key]; declared {
			return content
		}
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
