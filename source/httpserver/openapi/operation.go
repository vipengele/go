package openapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"go.vipengele.org/httpserver"
)

// Operation is a handler for the operation a document declares with a method and a path.
type Operation struct {
	method, path string
	endpoint     endpoint
}

// Operations lists the operations of a Controller.
type Operations []Operation

// Handler serves an operation with a request body of type In and a response body of type Out, either
// of which is NoBody when there is none.
//
// An error is answered as httpserver.Handler answers it: a *httpserver.Rejection as it is, and one
// that names no answer as a logged 500. Such an answer is not checked against the document. A nil
// Response with a nil error is a logged 500.
type Handler[In, Out any] func(ctx context.Context, req *Request[In]) (*Response[Out], error)

// Request is a request that passed the checks of its operation.
type Request[T any] struct {
	// Body is the decoded JSON body. A T of []byte receives the bytes of a body of any media type, and
	// a T of any those of one that is not JSON. A number within an any is a json.Number. Body is the
	// zero T when the request has no body, and nil for a raw handler when the body is not JSON.
	//
	// Only a body of application/json or a +json type is checked against its schema. One of another
	// media type is not, whatever the schema states: the handler must validate it.
	//
	// A member fills only the field of exactly its name, case included: an untagged field Name takes
	// "Name" and not "name". A field tagged case:ignore gives that up. A type with its own
	// UnmarshalJSON, or a json.RawMessage, receives the JSON as sent. Decoding that with encoding/json
	// ignores case, and so can fill a field from a member the document does not declare.
	//
	// A body the document accepts and T cannot hold is a mismatch between the two: the request is
	// answered 500, and what is logged does not quote the body. A whole number is instead refused with
	// a 400 where its field cannot hold it, or is an integer and the number is written as 1.0 or 1e2: a
	// schema of integers accepts both.
	//
	// Text that is not base64 for a []byte field is a 400 too, and so is a value refused by the UnmarshalJSON
	// or UnmarshalText of its own type, as time.Time refuses the leap second that the format date-time allows.
	// Each is logged as a Warn with a Go type and nothing of the body, since the cause can also be a type that
	// does not fit the document. An UnmarshalJSON that returns a *json.UnmarshalTypeError reports such a
	// mismatch itself.
	Body T
	// Path, Query, Header and Cookie hold the declared parameters that are present, by the name the
	// document gives them. A value is an int64, float64, bool or string, or an []any of those.
	Path, Query, Header, Cookie map[string]any
	// Operation is what the document declares. Every request of the operation shares it, so it must not
	// be changed.
	Operation *Declaration
}

// Response is what a Handler answers. It is checked against the document before any of it is sent.
type Response[T any] struct {
	// Status is the status of the response. Zero means 200.
	Status int
	// Header holds the headers of the response. Content-Type is application/json unless it is set here.
	Header http.Header
	// Body is sent as JSON. A []byte, in an any too, is sent as it is and needs its Content-Type set in
	// Header. A NoBody, or a nil any, sends no body.
	Body T
}

// NoBody is the type of the body of a request or a response that has none.
type NoBody struct{}

// Declaration is what a document declares of an operation.
type Declaration struct {
	// ID is the operationId, or empty.
	ID string
	// Method and Path are those of the document, with the parameters of the path in braces. A HEAD
	// request served by a GET operation has the Method GET.
	Method, Path string
	// Security holds the alternatives in effect, each the scopes needed by the name of their security
	// scheme. It is empty for an operation open to everyone.
	Security []map[string][]string
	// Examples holds the examples of the responses, ordered by status, media type and name.
	Examples []Example
}

// Example is an example a document gives of a response body.
type Example struct {
	// Status is the key of the response: a status, a range such as "2XX", or "default".
	Status string
	// MediaType is the key of the content, as the document writes it.
	MediaType string
	// Name is the name within `examples`, or empty for `example`.
	Name  string
	Value json.RawMessage
}

// GET returns the operation of GET on path, which is written as the document writes it. It also
// serves HEAD where the document does not declare that.
func GET[In, Out any](path string, handler Handler[In, Out]) Operation {
	return Typed(http.MethodGet, path, handler)
}

// POST returns the operation of POST on path, as GET does.
func POST[In, Out any](path string, handler Handler[In, Out]) Operation {
	return Typed(http.MethodPost, path, handler)
}

// PUT returns the operation of PUT on path, as GET does.
func PUT[In, Out any](path string, handler Handler[In, Out]) Operation {
	return Typed(http.MethodPut, path, handler)
}

// PATCH returns the operation of PATCH on path, as GET does.
func PATCH[In, Out any](path string, handler Handler[In, Out]) Operation {
	return Typed(http.MethodPatch, path, handler)
}

// DELETE returns the operation of DELETE on path, as GET does.
func DELETE[In, Out any](path string, handler Handler[In, Out]) Operation {
	return Typed(http.MethodDelete, path, handler)
}

// Typed returns the operation of method, in upper case, on path, which is written as the document
// writes it. An Operation of a nil handler fails Build.
func Typed[In, Out any](method, path string, handler Handler[In, Out]) Operation {
	return Operation{method: method, path: path, endpoint: typed(handler)}
}

// Raw returns the operation of method on path served by any http.Handler. RequestFrom gives it the
// checked request. A JSON body is decoded in its Body and can be read again from the http.Request. A
// body of another media type is not read before handler reads it from the http.Request, so that an
// upload can be streamed; its Body is then nil. Such a body is not checked against its schema: handler
// must validate it.
//
// Everything handler writes is the operation's response and is checked against the document, the
// refusals it writes itself included: one the document does not allow is replaced by a 500. The body
// of an error status that the document does not declare, or declares without content, passes only as
// application/problem+json. A JSON response is held until handler returns; one of another media type is
// sent as it is written. Flushing a response that is refused, through http.ResponseController, returns an
// error: a handler that streams should then return.
//
// A JSON response must not be compressed, or it is refused. Where the document allows an operation a JSON
// response, by a range too, the request has no Accept-Encoding, so a handler that compresses only on
// request, such as httputil.ReverseProxy, compresses none of its responses: compress in front of the server
// instead.
//
// An Operation of a nil handler fails Build.
func Raw(method, path string, handler http.Handler) Operation {
	if f, isFunc := handler.(http.HandlerFunc); handler == nil || isFunc && f == nil {
		return Operation{method: method, path: path}
	}
	return Operation{method: method, path: path, endpoint: func(w http.ResponseWriter, r *http.Request, in *input, declared *Declaration) error {
		req := newRequest[any](in, declared)
		if in.body != nil {
			if err := req.decode(in.body, true); err != nil {
				return err
			}
		}
		inner := r.WithContext(context.WithValue(r.Context(), requestKey{}, req))
		// net/http removes the files of a multipart form only from the request it made itself.
		defer func() {
			if inner.MultipartForm != nil {
				_ = inner.MultipartForm.RemoveAll()
			}
		}()
		handler.ServeHTTP(w, inner)
		return nil
	}}
}

// requestKey is the context key of the Request of a raw handler.
type requestKey struct{}

// RequestFrom returns the checked request a handler given to Raw serves, from the context of its
// http.Request. It is nil in any other context.
func RequestFrom(ctx context.Context) *Request[any] {
	req, _ := ctx.Value(requestKey{}).(*Request[any])
	return req
}

// endpoint serves a request that passed its checks, writing the response to w. Once it returns an
// error, what it wrote is not used.
type endpoint func(w http.ResponseWriter, r *http.Request, in *input, declared *Declaration) error

// typed returns nil for a nil handler.
func typed[In, Out any](handler Handler[In, Out]) endpoint {
	if handler == nil {
		return nil
	}
	return func(w http.ResponseWriter, r *http.Request, in *input, declared *Declaration) error {
		req := newRequest[In](in, declared)
		data := in.body
		if data == nil {
			var err error
			if data, err = io.ReadAll(r.Body); err != nil {
				return readRejection(err)
			}
		}
		if len(data) > 0 {
			if err := req.decode(data, in.body != nil); err != nil {
				return err
			}
		}
		res, err := handler(r.Context(), req)
		if err != nil {
			return err
		}
		if res == nil {
			return errors.New("openapi: the handler returned neither a response nor an error")
		}
		return res.write(w)
	}
}

// newRequest returns the request without its body.
func newRequest[T any](in *input, declared *Declaration) *Request[T] {
	return &Request[T]{Path: in.path, Query: in.query, Header: in.header, Cookie: in.cookie, Operation: declared}
}

// decode sets the Body of req to data, the body as sent.
func (req *Request[T]) decode(data []byte, isJSON bool) error {
	mismatch := func(detail string) error {
		return fmt.Errorf("openapi: the document accepts a request body the handler's %s cannot hold: %s", reflect.TypeFor[T](), detail)
	}
	switch body := any(&req.Body).(type) {
	case *[]byte:
		*body = data
		return nil
	case *NoBody:
		return mismatch("it is for no body")
	case *any:
		if !isJSON {
			*body = data
			return nil
		}
	}
	if !isJSON {
		return mismatch("the body is not JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&exactly{&req.Body}); err != nil { //nolint:staticcheck // SA9005 does not know UnmarshalJSONFrom
		// The text of a decoding error can quote the body, and so can UnmarshalTypeError.Field, which
		// holds the keys of the maps on the way to the value.
		if wrong := (*json.UnmarshalTypeError)(nil); errors.As(err, &wrong) {
			if number := strings.TrimPrefix(wrong.Value, "number "); isNumeric(wrong.Type.Kind()) && isNumber(number) {
				if _, _, whole := parseInteger(number); whole {
					return invalidRequest(httpserver.FieldError{
						In: "body", Message: "holds a number that is out of range, or an integer written with a fraction or an exponent",
					})
				}
			}
			if invalid := base64.CorruptInputError(0); errors.As(wrong, &invalid) {
				return unreadable("holds text that is not base64", wrong.Type.String())
			}
			return mismatch(fmt.Sprintf("decoding a value of type %v failed at byte offset %d", wrong.Type, wrong.Offset))
		}
		// The error of a type that decodes itself, such as the leap second time.Time does not take.
		return unreadable("holds a value that cannot be read", fmt.Sprintf("%T", err))
	}
	return nil
}

// unreadableError is why a body was refused by the type of a handler and not by the document. It is logged:
// where the document allows what the type never takes, every request fails and nothing else says so.
type unreadableError struct {
	cause string // the Go type of the error or of the field, since the text of the error can quote the body
}

func (e *unreadableError) Error() string { return "openapi: request body not read: " + e.cause }

func unreadable(message, cause string) error {
	rejection := invalidRequest(httpserver.FieldError{In: "body", Message: message})
	rejection.Err = &unreadableError{cause}
	return rejection
}

func isNumeric(kind reflect.Kind) bool { return reflect.Int <= kind && kind <= reflect.Float64 }

// exactly decodes into the value target points to, as encoding/json does but matching the names of
// fields with their case, as a schema does. A json.Decoder that decodes into it passes on its options,
// UseNumber included, which encoding/json/v2 has no option for.
type exactly struct{ target any }

// UnmarshalJSONFrom implements jsonv2.UnmarshalerFrom.
func (e *exactly) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	return jsonv2.UnmarshalDecode(decoder, e.target, jsonv2.MatchCaseInsensitiveNames(false))
}

func (res *Response[T]) write(w http.ResponseWriter) error {
	data, contentType, err := res.encode()
	if err != nil {
		return err
	}
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	for name, values := range res.Header {
		w.Header()[http.CanonicalHeaderKey(name)] = slices.Clone(values)
	}
	w.WriteHeader(cmp.Or(res.Status, http.StatusOK))
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter -- the body is JSON, or bytes the handler supplied, under a Content-Type the document declares
	_, _ = w.Write(data) // a client that has gone cannot be told
	return nil
}

// encode returns the body of res as it is sent, and the Content-Type it has where Header sets none,
// or "" where it has none of its own.
func (res *Response[T]) encode() (data []byte, contentType string, err error) {
	switch body := any(res.Body).(type) {
	case nil, NoBody:
		return nil, "", nil
	case []byte:
		return body, "", nil
	default:
		if data, err = json.Marshal(body); err != nil {
			// The text of an encoding error can quote the body.
			return nil, "", fmt.Errorf("openapi: the response body of type %T cannot be written as JSON: %T", body, err)
		}
		return data, "application/json", nil
	}
}

func declarationOf(op *operation) *Declaration {
	declared := &Declaration{ID: op.spec.OperationID, Method: op.method, Path: op.template.path, Examples: examplesOf(op)}
	for _, requirement := range requirementsOf(op.doc, op.spec) {
		declared.Security = append(declared.Security, requirement)
	}
	return declared
}

// examplesOf reads the values from the raw document, which keeps the numbers as written. An example
// named in `examples` is left out when its value is null or external.
func examplesOf(op *operation) []Example {
	var examples []Example
	if op.spec.Responses == nil {
		return nil
	}
	responses, _ := locate(op.raw, op.pointer, "responses")
	specs := op.spec.Responses.Map()
	for _, status := range slices.Sorted(maps.Keys(specs)) {
		content := specs[status].Value.Content
		if len(content) == 0 {
			continue
		}
		response, _ := locate(op.raw, responses, status)
		pointer, _ := locate(op.raw, response, "content")
		for _, mediaType := range slices.Sorted(maps.Keys(content)) {
			add := func(name string, value any) {
				data, _ := json.Marshal(value) // decoded JSON always marshals
				examples = append(examples, Example{Status: status, MediaType: mediaType, Name: name, Value: data})
			}
			at := pointer + "/" + escapePointer(mediaType)
			media, _ := lookup(op.raw, at).(map[string]any)
			if value, ok := media["example"]; ok {
				add("", value)
			}
			named := content[mediaType].Examples
			for _, name := range slices.Sorted(maps.Keys(named)) {
				if named[name].Value.Value == nil {
					continue
				}
				example, _ := locate(op.raw, at, "examples")
				value, _ := locate(op.raw, example+"/"+escapePointer(name), "value")
				add(name, lookup(op.raw, value))
			}
		}
	}
	return examples
}
