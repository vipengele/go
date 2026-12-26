package openapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/httpserver"
)

// taking declares a POST /a of a body of any type.
const taking = `{"/a":{"post":{"requestBody":{"content":{"application/json":{},"text/plain":{}}},` + noContent + `}}}`

// bodyOf sends a body to an operation whose request body is a T and returns what the handler got.
func bodyOf[T any](t *testing.T, contentType, body string) (got T, called bool, status int, log string) {
	t.Helper()
	h, logs := serverOf(t, apiOf(apiDocument(taking)).Handle(POST("/a", func(_ context.Context, req *Request[T]) (*Response[NoBody], error) {
		got, called = req.Body, true
		return &Response[NoBody]{Status: http.StatusNoContent}, nil
	})), nil)
	w := send(h, "POST", "/a", false, strings.NewReader(body), "Content-Type", contentType)
	return got, called, w.Code, fmt.Sprintf("%+v", logs.Records())
}

func wantBody[T any](t *testing.T, contentType, body string, want T) {
	t.Helper()
	got, called, status, _ := bodyOf[T](t, contentType, body)
	if !called || status != http.StatusNoContent || !reflect.DeepEqual(got, want) {
		t.Errorf("%T from %s %q = %#v, status %d, want %#v", want, contentType, body, got, status, want)
	}
}

func wantMismatch[T any](t *testing.T, contentType, body string, logged string) {
	t.Helper()
	_, called, status, log := bodyOf[T](t, contentType, body)
	if called || status != http.StatusInternalServerError || !strings.Contains(log, logged) || strings.Contains(log, "hunter2") {
		t.Errorf("%s %q = %d, called %t, log %s; want a 500 logging %q and no value", contentType, body, status, called, log, logged)
	}
}

func TestRequestBodyTypes(t *testing.T) {
	type pet struct {
		Name string    `json:"name"`
		Born time.Time `json:"born"`
	}
	type limits struct {
		Limits map[string]int `json:"limits"`
	}
	const jsonType, text = "application/json", "text/plain"
	wantBody(t, jsonType, `{"name":"Rex","extra":1}`, pet{Name: "Rex"})
	wantBody[any](t, jsonType, `{"n":12345678901234567890}`, map[string]any{"n": json.Number("12345678901234567890")})
	wantBody[any](t, jsonType, `1e999`, json.Number("1e999"))
	wantBody(t, jsonType, `[1]`, []byte(`[1]`))
	wantBody[any](t, text, "hello", []byte("hello"))
	wantBody(t, text, "hello", []byte("hello"))
	wantBody[any](t, "", "", nil)
	wantBody(t, "", "", pet{})
	wantBody(t, "", "", NoBody{})

	wantMismatch[pet](t, jsonType, `{"name":{"password":"hunter2"}}`, "type string failed at byte offset")
	wantMismatch[int](t, jsonType, `"hunter2"`, "type int failed at byte offset")
	wantMismatch[map[string]int](t, jsonType, `{"hunter2":"x"}`, "type int failed at byte offset")
	wantMismatch[limits](t, jsonType, `{"limits":{"hunter2":"x"}}`, "type int failed at byte offset")
	wantMismatch[pet](t, jsonType, `{"born":1}`, "type time.Time failed at byte offset")
	wantMismatch[pet](t, text, "hunter2", "the body is not JSON")
	wantMismatch[NoBody](t, jsonType, `{"a":"hunter2"}`, "it is for no body")
}

// wantRefusedValue expects a 400 and, when cause is not empty, a Warn that names it.
func wantRefusedValue[T any](t *testing.T, body, cause string) {
	t.Helper()
	_, called, status, log := bodyOf[T](t, "application/json", body)
	if called || status != http.StatusBadRequest || strings.Contains(log, "Level:ERROR") || strings.Contains(log, "hunter2") ||
		strings.Contains(log, "Level:WARN") != (cause != "") || !strings.Contains(log, cause) {
		t.Errorf("%T from %s = %d, called %t, log %s; want a 400, the cause %q and no value", *new(T), body, status, called, log, cause)
	}
}

// A schema accepts these numbers, so what the client sent is at fault and not the handler's type.
func TestWholeNumbersTheTypeCannotHold(t *testing.T) {
	wantRefusedValue[int](t, `1.0`, "")
	wantRefusedValue[int](t, `1e2`, "")
	wantRefusedValue[int](t, `99999999999999999999`, "")
	wantRefusedValue[uint64](t, `-1`, "")
	wantRefusedValue[float64](t, `1e999`, "")
	wantRefusedValue[map[string]*int](t, `{"hunter2":1.0}`, "")

	wantMismatch[int](t, "application/json", `1.5`, "type int failed at byte offset")
	wantMismatch[string](t, "application/json", `1`, "type string failed at byte offset")
	wantMismatch[bool](t, "application/json", `1`, "type bool failed at byte offset")
}

// The schema has no say in what these types take, so the client is at fault here too.
func TestValuesTheTypeRefuses(t *testing.T) {
	type event struct {
		At   time.Time  `json:"at"`
		Data []byte     `json:"data"`
		From netip.Addr `json:"from"`
	}
	wantRefusedValue[event](t, `{"at":"2016-12-31T23:59:60Z"}`, "*time.ParseError")
	wantRefusedValue[event](t, `{"at":"2024-06-30t23:59:00z"}`, "*time.ParseError")
	wantRefusedValue[event](t, `{"data":"hunter2!"}`, "[]uint8")
	wantRefusedValue[event](t, `{"from":"hunter2"}`, "netip.parseAddrError")
}

type numberHolder any

// ownDecoding decodes itself, and so gets the bytes of its value.
type ownDecoding struct{ sent string }

func (o *ownDecoding) UnmarshalJSON(data []byte) error {
	o.sent = string(data)
	return nil
}

// A member the schema judges as another name than a field's must not fill that field.
func TestRequestBodyMatchesNamesExactly(t *testing.T) {
	type user struct {
		Role string `json:"role"`
		Name string
	}
	type nested struct {
		User  user            `json:"user"`
		Users []user          `json:"users"`
		ByID  map[string]user `json:"byID"`
	}
	const jsonType = "application/json"
	wantBody(t, jsonType, `{"role":"member","ROLE":"admin"}`, user{Role: "member"})
	wantBody(t, jsonType, `{"ROLE":"admin","name":"x"}`, user{})
	wantBody(t, jsonType, `{"r\u006fle":"member","Name":"x"}`, user{Role: "member", Name: "x"})
	wantBody(t, jsonType, `{"user":{"Role":"admin"},"users":[{"Role":"admin"}],"byID":{"a":{"Role":"admin"}},"USER":{"role":"admin"}}`,
		nested{Users: []user{{}}, ByID: map[string]user{"a": {}}})

	type loose struct {
		Any   any             `json:"any"`
		Map   map[string]any  `json:"map"`
		Named numberHolder    `json:"named"`
		Raw   json.RawMessage `json:"raw"`
		Own   ownDecoding     `json:"own"`
	}
	wantBody(t, jsonType, `{"any":[{"n":1.10}],"map":{"n":12345678901234567890},"named":1e999,"raw":{"n": 1.0},"own":{"A": 1}}`, loose{
		Any:   []any{map[string]any{"n": json.Number("1.10")}},
		Map:   map[string]any{"n": json.Number("12345678901234567890")},
		Named: json.Number("1e999"),
		Raw:   json.RawMessage(`{"n": 1.0}`),
		Own:   ownDecoding{`{"A": 1}`},
	})
	wantMismatch[nested](t, jsonType, `{"byID":{"hunter2":{"role":1}}}`, "type string failed at byte offset 28")
}

func TestRequestTooLargeForTheHandler(t *testing.T) {
	for _, contentType := range []string{"application/json", "text/plain"} {
		var calls int
		srv, err := httpserver.New(apiOf(apiDocument(taking)).CatchAll(counting(&calls))).MaxBodyBytes(4).Build(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		w := send(srv.Handler, "POST", "/a", false, strings.NewReader("123456"), "Content-Type", contentType)
		wantProblem(t, w, http.StatusRequestEntityTooLarge, httpserver.CodeBodyTooLarge)
		if calls != 0 {
			t.Errorf("%s: the handler was called", contentType)
		}
	}
}

func TestRequestCarriesParametersAndDeclaration(t *testing.T) {
	doc := secured(`{"/a/{id}":{"parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string"}}],
		"get":{"operationId":"getA","security":[{"oauth":["b","a"],"key":[]},{}],"parameters":[
			{"name":"n","in":"query","schema":{"type":"integer"}},{"name":"absent","in":"query","schema":{}},
			{"name":"x-flag","in":"header","schema":{"type":"boolean"}},{"name":"c","in":"cookie","schema":{"type":"string"}}],` + noContent + `}}}`)
	var got Request[NoBody]
	h, _ := serverOf(t, apiOf(doc).Handle(GET("/a/{id}", func(_ context.Context, req *Request[NoBody]) (*Response[NoBody], error) {
		got = *req
		return &Response[NoBody]{Status: http.StatusNoContent}, nil
	})).Authorizer(authorize(allow)), alice())
	send(h, "HEAD", "/a/x%2Fy?n=7", true, nil, "X-Flag", "true", "Cookie", "c=v")
	want := Request[NoBody]{
		Path: map[string]any{"id": "x/y"}, Query: map[string]any{"n": int64(7)},
		Header: map[string]any{"x-flag": true}, Cookie: map[string]any{"c": "v"},
		Operation: &Declaration{ID: "getA", Method: "GET", Path: "/a/{id}",
			Security: []map[string][]string{{"oauth": {"b", "a"}, "key": {}}, {}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("request = %+v with %+v, want %+v with %+v", got, got.Operation, want, want.Operation)
	}
}

func TestDeclaredSecurity(t *testing.T) {
	doc := strings.Replace(secured(`{"/a":{"get":{},"put":{"security":[]}}}`), `"paths"`, `"security":[{"key":[]}],"paths"`, 1)
	operations, problems := loadStrings(t, doc)
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if got := declarationOf(operations[0]).Security; !reflect.DeepEqual(got, []map[string][]string{{"key": {}}}) {
		t.Errorf("inherited security = %v", got)
	}
	if got := declarationOf(operations[1]).Security; got != nil {
		t.Errorf("security of an open operation = %v", got)
	}
}

func TestExamples(t *testing.T) {
	doc := document(`"components":{
		"examples":{"shared":{"value":{"big":12345678901234567890}},"alias":{"$ref":"#/components/examples/shared"}},
		"responses":{"R":{"description":"r","content":{"text/plain":{"example":"hi"}}}}},
		"paths":{"/a":{"get":{"responses":{
			"default":{"$ref":"#/components/responses/R"},
			"2XX":{"description":"none"},
			"200":{"description":"ok","content":{"application/json":{"examples":{
				"b":{"$ref":"#/components/examples/alias"},"a/1":{"value":{"$ref":"literal"}},
				"external":{"externalValue":"https://example.com"}}},
				"Application/X+json":{"example":null}}}}}}}`)
	operations, problems := loadStrings(t, doc)
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	var got []string
	for _, e := range declarationOf(operations[0]).Examples {
		got = append(got, fmt.Sprintf("%s %s %q %s", e.Status, e.MediaType, e.Name, e.Value))
	}
	want := []string{
		`200 Application/X+json "" null`,
		`200 application/json "a/1" {"$ref":"literal"}`,
		`200 application/json "b" {"big":12345678901234567890}`,
		`default text/plain "" "hi"`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("examples = %q, want %q", got, want)
	}
}

func TestRawHandlerReadsTheRequestAndItsBody(t *testing.T) {
	if RequestFrom(t.Context()) != nil {
		t.Error("RequestFrom finds a request in an empty context")
	}
	for contentType, want := range map[string]any{"application/json": map[string]any{"a": json.Number("1")}, "text/plain": nil} {
		t.Run(contentType, func(t *testing.T) {
			var body any
			var read []byte
			h, _ := serverOf(t, apiOf(apiDocument(taking)).Handle(Raw("POST", "/a", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body = RequestFrom(r.Context()).Body
				read, _ = io.ReadAll(r.Body)
				w.WriteHeader(http.StatusNoContent)
			}))), nil)
			w := send(h, "POST", "/a", false, strings.NewReader(`{"a":1}`), "Content-Type", contentType)
			if w.Code != http.StatusNoContent || !reflect.DeepEqual(body, want) || string(read) != `{"a":1}` {
				t.Errorf("answer = %d, Body %#v, r.Body %q", w.Code, body, read)
			}
		})
	}
}

func TestRawHandlerStreamsAnUpload(t *testing.T) {
	upload := &unread{}
	h, _ := serverOf(t, apiOf(apiDocument(taking)).Handle(Raw("POST", "/a", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if upload.read {
			t.Error("the body is read before the handler reads it")
		}
		_, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))), nil)
	r := httptest.NewRequest("POST", "/a", upload)
	r.Host, r.ContentLength = "127.0.0.1", 9
	r.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent || !upload.read {
		t.Errorf("answer = %d, body read %t", w.Code, upload.read)
	}
}

// A form's parts that do not fit in memory are files, which nothing else removes.
func TestRawHandlerLeavesNoUploadedFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	files := func() int {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	for _, panics := range []bool{false, true} {
		t.Run(fmt.Sprintf("panics %t", panics), func(t *testing.T) {
			var form bytes.Buffer
			parts := multipart.NewWriter(&form)
			part, _ := parts.CreateFormFile("f", "f")
			_, _ = part.Write(make([]byte, 1000))
			_ = parts.Close()
			held := 0
			doc := apiDocument(`{"/a":{"post":{"requestBody":{"content":{"multipart/form-data":{}}},` + noContent + `}}}`)
			h, _ := serverOf(t, apiOf(doc).Handle(Raw("POST", "/a", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseMultipartForm(1); err != nil {
					t.Error(err)
				}
				held = files()
				if panics {
					panic("handler")
				}
				w.WriteHeader(http.StatusNoContent)
			}))), nil)
			send(h, "POST", "/a", false, &form, "Content-Type", parts.FormDataContentType())
			if held != 1 || files() != 0 {
				t.Errorf("files = %d while the handler runs and %d after it, want 1 and 0", held, files())
			}
		})
	}
}

func TestRawResponsesAreChecked(t *testing.T) {
	doc := apiDocument(`{"/a":{"get":{` + noContent + `}}}`)
	tests := []struct {
		name, contentType string
		status, want      int
	}{
		{"declared", "", 204, 204},
		{"undeclared status", "", 202, 500},
		{"undeclared refusal", "text/plain", 409, 500},
		{"undeclared refusal as a problem", "application/problem+json", 409, 409},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h, _ := serverOf(t, apiOf(doc).Handle(Raw("GET", "/a", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if test.contentType != "" {
					w.Header().Set("Content-Type", test.contentType)
				}
				w.WriteHeader(test.status)
			}))), nil)
			if w := send(h, "GET", "/a", false, nil); w.Code != test.want {
				t.Errorf("answer = %d, want %d", w.Code, test.want)
			}
		})
	}
}

func TestABodyThatCannotBeEncodedHasNoBytesAndNoType(t *testing.T) {
	data, contentType, err := (&Response[any]{Body: func() {}}).encode()
	if data != nil || contentType != "" || err == nil {
		t.Errorf("got %q, type %q, %v, want an error alone", data, contentType, err)
	}
}

func TestResponseVariants(t *testing.T) {
	doc := apiDocument(`{"/a":{"get":{"responses":{
		"200":{"description":"ok","content":{"application/json":{"schema":{"type":["object","null"]}},"application/x+json":{},"image/png":{}}},
		"204":{"description":"none"}}}}}`)
	type pet struct {
		Name string `json:"name"`
	}
	typeOf := func(contentType string) http.Header { return http.Header{"content-type": {contentType}} }
	tests := []struct {
		name string
		op   Operation
		want string // status, Content-Type and body
	}{
		{"json", answering(&Response[pet]{Body: pet{"Rex"}}), `200 application/json {"name":"Rex"}`},
		{"json within any", answering(&Response[any]{Body: pet{"Rex"}}), `200 application/json {"name":"Rex"}`},
		{"nil pointer is null", answering(&Response[*pet]{}), `200 application/json null`},
		{"another json type", answering(&Response[pet]{Header: typeOf("application/x+json")}), `200 application/x+json {"name":""}`},
		{"bytes", answering(&Response[[]byte]{Header: typeOf("image/png"), Body: []byte("png")}), `200 image/png png`},
		{"bytes within any", answering(&Response[any]{Header: typeOf("image/png"), Body: []byte("png")}), `200 image/png png`},
		{"bytes of json are checked", answering(&Response[[]byte]{Header: typeOf("application/json"), Body: []byte("[]")}), `500`},
		{"bytes without a type", answering(&Response[[]byte]{Body: []byte("{}")}), `500`},
		{"empty bytes", answering(&Response[[]byte]{Status: 204, Body: []byte{}}), `204  `},
		{"no body", answering(&Response[NoBody]{Status: 204}), `204  `},
		{"nil any", answering(&Response[any]{Status: 204}), `204  `},
		{"no body within any", answering(&Response[any]{Status: 204, Body: NoBody{}}), `204  `},
		{"no body where one is declared", answering(&Response[NoBody]{}), `500`},
		{"body where none is declared", answering(&Response[pet]{Status: 204}), `500`},
		{"not json", answering(&Response[any]{Body: func() {}}), `500`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h, logs := serverOf(t, apiOf(doc).Handle(test.op), nil)
			w := send(h, "GET", "/a", false, nil)
			got := fmt.Sprintf("%d %s %s", w.Code, w.Header().Get("Content-Type"), w.Body)
			if test.want == "500" {
				wantProblem(t, w, http.StatusInternalServerError, httpserver.CodeInternal)
				wantErrors(t, logs, 1)
			} else if got != test.want {
				t.Errorf("answer = %q, want %q", got, test.want)
			}
		})
	}
}

// answering is GET /a answered with res.
func answering[T any](res *Response[T]) Operation {
	return GET("/a", func(context.Context, *Request[NoBody]) (*Response[T], error) { return res, nil })
}

func TestRawHandlerIsNotAskedToCompress(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			_, _ = io.WriteString(w, `{"n":1}`)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		_, _ = io.WriteString(z, `{"n":1}`)
		_ = z.Close()
	}))
	defer backend.Close()
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	h, _ := serverOf(t, apiOf(apiDocument(`{"/a":{"get":{`+integerAnswer+`}}}`)).
		Handle(Raw("GET", "/a", httputil.NewSingleHostReverseProxy(target))), nil)
	r := httptest.NewRequest("GET", "/a", nil)
	r.Host = "127.0.0.1"
	r.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Body.String() != `{"n":1}` || w.Header().Get("Content-Encoding") != "" {
		t.Errorf("answer = %d %v %q, want the JSON as it is", w.Code, w.Header(), w.Body)
	}
	if r.Header.Get("Accept-Encoding") != "gzip" {
		t.Error("the header of the server's own request changed")
	}
}

func TestAcceptEncodingReachesOperationsWithoutAJSONResponse(t *testing.T) {
	for content, want := range map[string]string{
		`"text/csv":{}`: "gzip", `"application/json":{}`: "", `"text/csv":{},"application/a+json":{}`: "", `"*/*":{}`: "",
	} {
		got := "not called"
		doc := apiDocument(`{"/a":{"get":{"responses":{"200":{"description":"","content":{` + content + `}},"204":{"description":""}}}}}`)
		h, _ := serverOf(t, apiOf(doc).Handle(Raw("GET", "/a", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Get("Accept-Encoding")
			w.WriteHeader(http.StatusNoContent)
		}))), nil)
		send(h, "GET", "/a", false, nil, "Accept-Encoding", "gzip")
		if got != want {
			t.Errorf("%s: Accept-Encoding = %q, want %q", content, got, want)
		}
	}
}
