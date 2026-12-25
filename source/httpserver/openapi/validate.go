package openapi

import (
	"bytes"
	"cmp"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"go.vipengele.org/httpserver"
)

// input is what a request that passes its checks carries.
type input struct {
	// The values of the declared parameters that are present, by declared name: int64, float64,
	// bool, string, or []any of those.
	path, query, header, cookie map[string]any
	// body is the JSON body as sent. It is nil when there is none or it is not JSON, in which case a
	// declared body is still unread in the request.
	body []byte
}

// request checks r, whose path parameters are those of its match, percent-encoded. The error is a
// *httpserver.Rejection. A JSON body it reads can be read again from r.Body.
func (c *checker) request(r *http.Request, pathParams map[string]string) (*input, error) {
	schema, data, present, err := c.readBody(r)
	if err != nil {
		return nil, err
	}
	var document any
	if data != nil {
		document, err = decodeBody(data)
		if err != nil {
			return nil, &httpserver.Rejection{
				Status: http.StatusBadRequest, Code: httpserver.CodeBadRequest,
				Message: "request body is not valid JSON", Err: err,
			}
		}
	}

	result := &input{path: map[string]any{}, query: map[string]any{}, header: map[string]any{}, cookie: map[string]any{}, body: data}
	invalid := c.readParams(r, pathParams, result)
	switch {
	case !present && c.body != nil && c.body.required:
		invalid = append(invalid, httpserver.FieldError{In: "body", Message: "is required"})
	case data != nil && schema != nil:
		invalid = append(invalid, checkBody(schema, document)...)
	}
	if len(invalid) > 0 {
		invalid = invalid[:min(len(invalid), maxErrors)]
		return nil, &httpserver.Rejection{
			Status: http.StatusBadRequest, Code: httpserver.CodeBadRequest,
			Message: "request is invalid", Errors: invalid,
		}
	}
	return result, nil
}

// decodeBody decodes a JSON body, of a request or a response, in which no object repeats a name.
func decodeBody(data []byte) (any, error) {
	value, err := decodeJSON(data)
	// Decoders differ in which of two members of one name they keep, so whoever reads the body could get
	// the one that was not judged. encoding/json reads invalid UTF-8 as U+FFFD, and names are compared so.
	if err == nil && !jsontext.Value(data).IsValid(jsontext.AllowInvalidUTF8(true)) {
		return nil, errors.New("openapi: an object of a body repeats a name")
	}
	return value, err
}

// readBody reports whether r has a body and, for a JSON one, reads it and returns its schema, if any.
func (c *checker) readBody(r *http.Request) (schema *jsonschema.Schema, data []byte, present bool, err error) {
	present = r.ContentLength > 0
	if r.ContentLength < 0 { // the length is unknown until a byte is read
		var first [1]byte
		n, err := io.ReadFull(r.Body, first[:])
		if n == 0 && !errors.Is(err, io.EOF) {
			return nil, nil, false, readRejection(err)
		}
		if present = n > 0; present {
			r.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(first[:]), r.Body), r.Body}
		}
	}
	if !present {
		return nil, nil, false, nil
	}

	unsupported := &httpserver.Rejection{
		Status: http.StatusUnsupportedMediaType, Code: httpserver.CodeUnsupportedMediaType,
		Message: "Content-Type is not accepted",
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || c.body == nil {
		return nil, nil, true, unsupported
	}
	schema, declared := matchMedia(c.body.content, mediaType)
	if !declared {
		return nil, nil, true, unsupported
	}
	if !isJSON(mediaType) {
		return nil, nil, true, nil
	}
	data, err = io.ReadAll(r.Body)
	if err != nil {
		return nil, nil, true, readRejection(err)
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	return schema, data, true, nil
}

func readRejection(err error) *httpserver.Rejection {
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
		return &httpserver.Rejection{
			Status: http.StatusRequestEntityTooLarge, Code: httpserver.CodeBodyTooLarge,
			Message: "request body is too large", Err: err,
		}
	}
	return &httpserver.Rejection{
		Status: http.StatusBadRequest, Code: httpserver.CodeBadRequest,
		Message: "request body cannot be read", Err: err,
	}
}

// matchMedia looks up the media type itself, then its type/*, then */*.
func matchMedia(content map[string]*jsonschema.Schema, mediaType string) (*jsonschema.Schema, bool) {
	major, _, _ := strings.Cut(mediaType, "/")
	for _, key := range []string{mediaType, major + "/*", "*/*"} {
		if schema, ok := content[key]; ok {
			return schema, true
		}
	}
	return nil, false
}

func isJSON(mediaType string) bool {
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// readParams fills result with the parameters of r and returns what is wrong with them, in the order
// of their declaration, undeclared query parameters last.
func (c *checker) readParams(r *http.Request, pathParams map[string]string, result *input) []httpserver.FieldError {
	query, wellFormed := rawQuery(r.URL.RawQuery)
	var invalid []httpserver.FieldError
	declared := map[string]bool{}
	for _, p := range c.params {
		fail := func(message string) {
			invalid = append(invalid, httpserver.FieldError{In: p.in, Path: p.name, Message: message})
		}
		var values map[string]any
		var items []string
		var repeated bool
		switch p.in {
		case "path":
			values = result.path
			items = p.split(pathParams[p.name], url.PathUnescape)
		case "header":
			values = result.header
			if lines := r.Header.Values(p.name); len(lines) > 0 {
				items = p.split(strings.Join(lines, ","), func(s string) (string, error) {
					if p.array {
						s = strings.Trim(s, " \t")
					}
					return s, nil
				})
			}
		case "query":
			values = result.query
			declared[p.name] = true
			switch raw := query[p.name]; {
			case p.array && p.explode:
				for _, value := range raw {
					decoded, _ := url.QueryUnescape(value) // rawQuery keeps only what decodes
					items = append(items, decoded)
				}
			case len(raw) > 1:
				repeated = true
			case len(raw) == 1:
				items = p.split(raw[0], url.QueryUnescape)
			}
		case "cookie":
			values = result.cookie
			asSent := func(s string) (string, error) { return s, nil }
			for _, cookie := range r.CookiesNamed(p.name) {
				if p.array && p.explode {
					items = append(items, cookie.Value)
					continue
				}
				items = p.split(cookie.Value, asSent)
				break
			}
		}

		switch {
		case repeated:
			fail("must not be repeated")
		case items == nil:
			if p.required {
				fail("is required")
			}
		default:
			value, err := p.value(items)
			if err != nil {
				fail(err.Error())
				continue
			}
			messages := map[string]bool{}
			refused := map[string]bool{} // the items at fault, by index
			check(p.schema, value, func(f failure) {
				messages[f.message] = true
				if len(f.location) > 0 {
					refused[f.location[0]] = true
				}
			})
			if len(messages) > 0 {
				second := p.secondValue(items, value, refused)
				if judgeOf(p.schema).Validate(second) == nil {
					value = second
					clear(messages)
				}
			}
			values[p.name] = value
			for _, message := range slices.Sorted(maps.Keys(messages)) {
				fail(message)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(query)) {
		if !declared[name] {
			invalid = append(invalid, httpserver.FieldError{In: "query", Path: name, Message: "is not a declared parameter"})
		}
	}
	if !wellFormed {
		invalid = append(invalid, httpserver.FieldError{In: "query", Message: "is malformed"})
	}
	return invalid
}

// split returns the decoded items of a raw value. An array is split at its commas before decoding, so
// that an encoded comma stays within its item.
func (p *parameter) split(raw string, decode func(string) (string, error)) []string {
	items := []string{raw}
	if p.array {
		items = strings.Split(raw, ",")
	}
	for i, item := range items {
		items[i], _ = decode(item) // every raw value given here decodes
	}
	return items
}

func (p *parameter) value(items []string) (any, error) {
	if !p.array {
		return p.convert(items[0])
	}
	values := make([]any, len(items))
	for i, item := range items {
		value, err := p.readingsAt(i).convert(item)
		if err != nil {
			return nil, err
		}
		values[i] = value
	}
	return values, nil
}

// readingsAt returns the readings of the item at position i of an array.
func (p *parameter) readingsAt(i int) readings {
	if i < len(p.prefix) {
		return p.prefix[i]
	}
	return p.readings
}

// secondValue returns value, which the schema refused, with the second reading of the refused items.
// Where the schema refused the array as a whole, as an anyOf around it does, every item gets its
// second reading: an array that is valid only with some of them is then not found.
func (p *parameter) secondValue(items []string, value any, refused map[string]bool) any {
	if !p.array {
		return p.second(items[0], value)
	}
	values := slices.Clone(value.([]any))
	for i, item := range items {
		if len(refused) == 0 || refused[strconv.Itoa(i)] {
			values[i] = p.readingsAt(i).second(item, values[i])
		}
	}
	return values
}

// rawQuery groups the values of a query string by decoded name, leaving the values encoded. It
// reports false when a part is malformed, and leaves that part out.
func rawQuery(query string) (map[string][]string, bool) {
	values := map[string][]string{}
	wellFormed := true
	for part := range strings.SplitSeq(query, "&") {
		if part == "" {
			continue
		}
		name, value, _ := strings.Cut(part, "=")
		name, nameErr := url.QueryUnescape(name)
		_, valueErr := url.QueryUnescape(value)
		if nameErr != nil || valueErr != nil || strings.Contains(part, ";") {
			wellFormed = false
			continue
		}
		values[name] = append(values[name], value)
	}
	return values, wellFormed
}

// The client chooses how many values of a request fail and how long the names above them are, so the
// errors of a refusal are bounded: without both bounds their size is quadratic in that of the body.
const (
	maxErrors     = 100  // the most errors a refusal lists
	maxPathLength = 1024 // the most bytes of a JSON Pointer
)

// maxDepth is the most levels of arrays and objects a request body nests. The validator can copy the
// whole location of a value for every element of it, even when it judges for a verdict alone, so with
// a recursive schema the CPU time of a valid body is the number of its values times their depth.
const maxDepth = 100

// deeper reports whether value nests more than levels arrays and objects. It goes no further down than
// that.
func deeper(value any, levels int) bool {
	switch value := value.(type) {
	case map[string]any:
		if levels == 0 {
			return true
		}
		for _, member := range value {
			if deeper(member, levels-1) {
				return true
			}
		}
	case []any:
		if levels == 0 {
			return true
		}
		for _, element := range value {
			if deeper(element, levels-1) {
				return true
			}
		}
	}
	return false
}

// checkBody returns the first maxErrors things wrong with a decoded request body, ordered by the
// tokens of their paths and then by message. A body nested deeper than maxDepth has that one error and
// is not validated.
func checkBody(schema *jsonschema.Schema, document any) []httpserver.FieldError {
	if deeper(document, maxDepth) {
		return []httpserver.FieldError{{In: "body", Message: "is nested too deeply"}}
	}
	type listed struct {
		tokens  []string // of the path
		message string
	}
	order := func(a, b listed) int {
		return cmp.Or(slices.Compare(a.tokens, b.tokens), cmp.Compare(a.message, b.message))
	}
	// One value has a failure for each name it lacks or may not have, all at the whole of its path. So only
	// the first maxErrors are held at any time, with a copy of their tokens.
	var first []listed // in order, without duplicates
	var path []string  // reused for each failure
	check(schema, document, func(f failure) {
		path = append(path[:0], f.location...)
		if f.property != nil {
			path = append(path, *f.property)
		}
		next := listed{within(path), f.message}
		i, found := slices.BinarySearchFunc(first, next, order)
		if found || i == maxErrors {
			return
		}
		next.tokens = slices.Clone(next.tokens)
		first = slices.Insert(first[:min(len(first), maxErrors-1)], i, next)
	})

	var invalid []httpserver.FieldError
	for _, l := range first {
		invalid = append(invalid, httpserver.FieldError{In: "body", Path: pointerOf(l.tokens), Message: l.message})
	}
	return invalid
}

// maxNumberLength is the most characters a number in a body is written with.
const maxNumberLength = 1000

// hugeNumber returns the location of a number that is written with more than maxNumberLength
// characters or whose exponent has more than three digits, innermost token first. The location is
// built only on the way back from such a number: one built on the way down copies every enclosing key
// for each value, which is quadratic in the size of the body.
func hugeNumber(value any) ([]string, bool) {
	switch value := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(value)) {
			if location, found := hugeNumber(value[key]); found {
				return append(location, key), true
			}
		}
	case []any:
		for i, element := range value {
			if location, found := hugeNumber(element); found {
				return append(location, strconv.Itoa(i)), true
			}
		}
	case json.Number:
		_, exponent, _ := strings.Cut(strings.ToLower(value.String()), "e")
		return nil, len(value) > maxNumberLength || len(strings.TrimLeft(exponent, "+-0")) > 3
	}
	return nil, false
}

// within returns the leading tokens of location whose JSON Pointer has at most maxPathLength bytes.
func within(location []string) []string {
	length := 0
	for i, token := range location {
		if len(token) >= maxPathLength-length { // before a long token is read through
			return location[:i]
		}
		length += 1 + len(token) + strings.Count(token, "~") + strings.Count(token, "/") // escaping
		if length > maxPathLength {
			return location[:i]
		}
	}
	return location
}

// pointerOf returns the JSON Pointer of location. One longer than maxPathLength is cut back to that of
// the innermost enclosing value that fits.
func pointerOf(location []string) string {
	var pointer strings.Builder
	for _, token := range within(location) {
		pointer.WriteString("/" + escapePointer(token))
	}
	return pointer.String()
}

// failure is one rule of a schema that a value breaks.
type failure struct {
	location []string // the value the rule applies to
	schema   string   // the URL of the schema stating the rule, "" for a number out of range
	property *string  // the property of that value at fault, when the rule forbids it
	keyword  string
	message  string // for a client: it names the rule and nothing of the value
}

// The validator copies the location of a value into each error about it and holds all of them at once,
// so its memory is the number of wrong values times their depth, which a client chooses. These bound
// it: check lists the failures of an invalid value only when they fit were every value in it wrong.
// The schema is not read, so a value that breaks many of its rules takes more than the estimate, and so
// does one that lacks many required properties: the validator holds some 25 bytes for each of them.
const (
	maxFailuresSize  = 64 << 20 // the most bytes the failures of a value are estimated to take
	failureSize      = 1024     // of the failures of one value behind a $ref, without their locations
	failureLevelSize = 128      // of their locations, for each array and object around the value
)

// afterFailures returns what is left of size bytes once every value in value, itself at depth, has
// failed. It stops at a negative result, which is then not the whole shortfall.
func afterFailures(size int, value any, depth int) int {
	size -= failureSize + depth*failureLevelSize
	switch value := value.(type) {
	case map[string]any:
		for _, member := range value {
			if size < 0 {
				break
			}
			size = afterFailures(size, member, depth+1)
		}
	case []any:
		for _, element := range value {
			if size < 0 {
				break
			}
			size = afterFailures(size, element, depth+1)
		}
	}
	return size
}

// judgeOf returns a schema that accepts the same values as schema and whose errors hold no location: the
// library evaluates an "if" for its verdict alone. It must not reach a $recursiveRef or $dynamicRef,
// which the library follows through a field of every schema around it that only its compiler sets; no
// document that holds one is loaded.
func judgeOf(schema *jsonschema.Schema) *jsonschema.Schema {
	return &jsonschema.Schema{If: schema, Else: &jsonschema.Schema{Bool: new(false)}}
}

// check calls visit for each rule of schema that value breaks, in no particular order. A number that is
// out of range is the only failure reported, and the value is then not validated. An invalid value whose
// failures could take more than maxFailuresSize has one failure for the whole of it.
func check(schema *jsonschema.Schema, value any, visit func(failure)) {
	// The validator's arithmetic on a number with many digits or a huge exponent takes unbounded time,
	// or panics.
	if location, found := hugeNumber(value); found {
		slices.Reverse(location)
		visit(failure{location: location, keyword: "number", message: "is out of range"})
		return
	}
	if judgeOf(schema).Validate(value) == nil {
		return
	}
	if afterFailures(maxFailuresSize, value, 0) < 0 {
		visit(failure{
			schema: schema.Location, keyword: "schema",
			message: "does not match its schema and is too large for its errors to be listed",
		})
		return
	}
	visitFailures(schema.Validate(value).(*jsonschema.ValidationError), visit) // Validate returns no other error
}

// visitFailures calls visit for each leaf of a validation error. A keyword with alternative or counted
// subschemas is one leaf, at the value it applies to.
func visitFailures(err *jsonschema.ValidationError, visit func(failure)) {
	var keyword string
	if path := err.ErrorKind.KeywordPath(); len(path) > 0 {
		keyword = path[0]
	}
	one := func(message string) {
		visit(failure{location: err.InstanceLocation, schema: err.SchemaURL, keyword: keyword, message: message})
	}
	missing := func(names []string) {
		for _, name := range names {
			one("is missing the property " + strconv.Quote(name))
		}
	}
	number := func(rule string, limit interface{ Float64() (float64, bool) }) {
		value, _ := limit.Float64()
		one(rule + " " + strconv.FormatFloat(value, 'g', -1, 64))
	}
	count := func(rule string, limit int, unit string) {
		one(rule + " " + strconv.Itoa(limit) + " " + unit)
	}

	switch k := err.ErrorKind.(type) {
	case *kind.Schema, *kind.Group, *kind.Reference, *kind.AllOf:
		for _, cause := range err.Causes {
			visitFailures(cause, visit)
		}
	case *kind.AdditionalProperties:
		for _, name := range k.Properties {
			visit(failure{
				location: err.InstanceLocation, schema: err.SchemaURL, property: &name, keyword: keyword, message: "is not allowed",
			})
		}
	case *kind.FalseSchema:
		keyword = "false schema"
		one("is not allowed")
	case *kind.Required:
		missing(k.Missing)
	case *kind.DependentRequired:
		missing(k.Missing)
	case *kind.Dependency:
		missing(k.Missing)
	case *kind.Type:
		one("must be " + strings.Join(k.Want, " or "))
	case *kind.Enum:
		one("must be one of the allowed values")
	case *kind.Const:
		one("must be the allowed value")
	case *kind.Format:
		one("must be a valid " + k.Want)
	case *kind.Pattern:
		one("does not match the required pattern")
	case *kind.MinLength:
		count("must have at least", k.Want, "characters")
	case *kind.MaxLength:
		count("must have at most", k.Want, "characters")
	case *kind.MinItems:
		count("must have at least", k.Want, "items")
	case *kind.MaxItems:
		count("must have at most", k.Want, "items")
	case *kind.MinProperties:
		count("must have at least", k.Want, "properties")
	case *kind.MaxProperties:
		count("must have at most", k.Want, "properties")
	case *kind.Minimum:
		number("must be at least", k.Want)
	case *kind.Maximum:
		number("must be at most", k.Want)
	case *kind.ExclusiveMinimum:
		number("must be greater than", k.Want)
	case *kind.ExclusiveMaximum:
		number("must be less than", k.Want)
	case *kind.MultipleOf:
		number("must be a multiple of", k.Want)
	case *kind.UniqueItems:
		one("must not have duplicate items")
	case *kind.AnyOf:
		one("must match an allowed schema")
	case *kind.OneOf:
		one("must match exactly one allowed schema")
	case *kind.PropertyNames:
		visit(failure{
			location: err.InstanceLocation,
			schema:   err.SchemaURL + "/propertyNames", // the error names the schema around it
			keyword:  keyword, message: "has an invalid property name",
		})
	default:
		one("is invalid")
	}
}

// refusal says why a response is not sent. All it holds comes from the document or this package,
// nothing from the response, so it can be logged: a property name of a body can be personal data or a
// secret, which rules out the JSON Pointer of the value at fault.
type refusal struct {
	keyword  string // "status", "content type", "body", "json", "number", "schema" or the schema keyword that failed
	location string // JSON Pointer, within the document, of the schema whose keyword failed; "" otherwise
}

func (r *refusal) Error() string {
	text := "openapi: response refused: " + r.keyword
	if r.location != "" {
		text += " at " + r.location
	}
	return text
}

type responseMode int

const (
	undecided responseMode = iota
	held                   // judged when the handler returns
	streamed               // sent as it is written
	refused                // swallowed
)

// response is the writer a handler answers through. Nothing of a response the document does not
// allow, headers included, reaches the outer writer. It has no Unwrap and no Hijack, since either
// would get round the check; a streamed response can be flushed, and the deadlines of the request can
// be moved, which sends nothing.
type response struct {
	outer    http.ResponseWriter
	declared map[string]map[string]*jsonschema.Schema
	head     bool // the request is HEAD, so no body is sent
	// The operation is declared as HEAD, so its handler has no body to write and one that writes none
	// has none checked. A GET operation that serves HEAD writes its body, which is checked.
	headOperation bool
	header        http.Header
	sent          http.Header // header as it was when the status was decided

	mode    responseMode
	status  int
	content bool // the status declares a body
	schema  *jsonschema.Schema
	body    bytes.Buffer
	err     *refusal
}

// response returns a writer for the response to r, which is finished once the handler returns.
func (c *checker) response(w http.ResponseWriter, r *http.Request) *response {
	return &response{
		outer: w, declared: c.answer, head: r.Method == http.MethodHead, headOperation: c.head, header: w.Header().Clone(),
	}
}

func (w *response) Header() http.Header { return w.header }

func (w *response) WriteHeader(status int) {
	if w.mode != undecided {
		return
	}
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		// An informational response takes the handler's headers without leaving them behind.
		before := w.outer.Header().Clone()
		replaceHeader(w.outer.Header(), w.header)
		w.outer.WriteHeader(status)
		replaceHeader(w.outer.Header(), before)
		return
	}
	w.decide(status)
}

func replaceHeader(to, from http.Header) {
	clear(to)
	maps.Copy(to, from)
}

func (w *response) decide(status int) {
	w.status = status
	w.sent = w.header.Clone()
	mediaType, _, err := mime.ParseMediaType(w.header.Get("Content-Type"))
	if err != nil {
		mediaType = ""
	}

	content, declared := w.declared[strconv.Itoa(status)]
	if !declared {
		content, declared = w.declared[strconv.Itoa(status/100)+"XX"]
	}
	if !declared {
		content, declared = w.declared["default"]
	}
	if !declared {
		if status >= 400 && status <= 599 && mediaType == "application/problem+json" {
			w.stream()
			return
		}
		w.refuse("status", "")
		return
	}

	w.content = len(content) > 0
	bodyless := status == http.StatusNoContent || status == http.StatusNotModified
	if !w.content || bodyless && w.header.Get("Content-Type") == "" {
		w.content = false
		w.mode = held
		return
	}
	schema, ok := matchMedia(content, mediaType)
	switch {
	case mediaType == "" || !ok:
		w.refuse("content type", "")
	case isJSON(mediaType):
		w.mode, w.schema = held, schema
	default:
		w.stream()
	}
}

func (w *response) stream() {
	w.mode = streamed
	replaceHeader(w.outer.Header(), w.sent)
	w.outer.WriteHeader(w.status)
}

func (w *response) refuse(keyword, location string) {
	w.mode = refused
	w.err = &refusal{keyword: keyword, location: location}
}

func (w *response) Write(data []byte) (int, error) {
	if w.mode == undecided {
		w.decide(http.StatusOK)
	}
	switch {
	case w.mode == streamed && !w.head:
		return w.outer.Write(data)
	case w.mode == held && !w.content && len(data) > 0:
		w.refuse("body", "")
	case w.mode == held:
		w.body.Write(data)
	}
	return len(data), nil
}

// Flush implements http.Flusher.
func (w *response) Flush() { _ = w.FlushError() }

// FlushError flushes a streamed response. A held one is sent only once it has been checked.
func (w *response) FlushError() error {
	if w.mode == undecided {
		w.decide(http.StatusOK)
	}
	if w.mode != streamed {
		return nil
	}
	return http.NewResponseController(w.outer).Flush()
}

// SetReadDeadline sets the read deadline of the request, as http.ResponseController does.
func (w *response) SetReadDeadline(deadline time.Time) error {
	return http.NewResponseController(w.outer).SetReadDeadline(deadline)
}

// SetWriteDeadline sets the write deadline of the response, as http.ResponseController does.
func (w *response) SetWriteDeadline(deadline time.Time) error {
	return http.NewResponseController(w.outer).SetWriteDeadline(deadline)
}

// finish checks and sends what is held. A handler that wrote nothing answered 200 with no body. The
// error is a *refusal, and then nothing has been sent.
func (w *response) finish() error {
	if w.mode == undecided {
		w.decide(http.StatusOK)
	}
	if w.mode == held {
		w.send()
	}
	if w.err != nil {
		return w.err
	}
	return nil
}

func (w *response) send() {
	bodyless := w.status == http.StatusNoContent || w.status == http.StatusNotModified
	switch {
	case bodyless && w.body.Len() > 0:
		w.refuse("body", "")
		return
	case w.content && !bodyless && (!w.headOperation || w.body.Len() > 0):
		value, err := decodeBody(w.body.Bytes())
		if err != nil {
			w.refuse("json", "")
			return
		}
		if w.schema != nil {
			var first *failure
			check(w.schema, value, func(f failure) {
				if first == nil || cmp.Or(cmp.Compare(f.schema, first.schema), cmp.Compare(f.keyword, first.keyword)) < 0 {
					first = &f
				}
			})
			if first != nil {
				// The library builds the fragment from the document and escapes it, so it always decodes.
				_, fragment, _ := strings.Cut(first.schema, "#")
				pointer, _ := url.PathUnescape(fragment)
				w.refuse(first.keyword, pointer)
				return
			}
		}
		w.sent.Set("Content-Length", strconv.Itoa(w.body.Len()))
	}
	replaceHeader(w.outer.Header(), w.sent)
	w.outer.WriteHeader(w.status)
	if !w.head && w.body.Len() > 0 {
		_, _ = w.outer.Write(w.body.Bytes()) // a client that has gone cannot be told
	}
}
