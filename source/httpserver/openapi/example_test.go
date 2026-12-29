package openapi_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing/fstest"

	"go.vipengele.org/commons/securityctx"
	"go.vipengele.org/httpserver"
	"go.vipengele.org/httpserver/openapi"
)

const petsDocument = `{
	"openapi": "3.1.0",
	"info": {"title": "Pets", "version": "1"},
	"components": {
		"securitySchemes": {"token": {"type": "http", "scheme": "bearer"}},
		"schemas": {"Pet": {
			"type": "object", "required": ["name"], "additionalProperties": false,
			"properties": {"name": {"type": "string", "minLength": 1, "maxLength": 100}}
		}}
	},
	"paths": {
		"/pets/{id}": {"get": {
			"parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "integer"}}],
			"responses": {"200": {"description": "The pet", "content": {
				"application/json": {"schema": {"$ref": "#/components/schemas/Pet"}}}}}
		}},
		"/pets": {"post": {
			"security": [{"token": []}],
			"requestBody": {"required": true, "content": {
				"application/json": {"schema": {"$ref": "#/components/schemas/Pet"}}}},
			"responses": {"201": {"description": "Created"}}
		}}
	}
}`

type Pet struct {
	Name string `json:"name"`
}

// Pets is a controller.
type Pets struct {
	byID map[int64]Pet
}

func (p *Pets) Operations() openapi.Operations {
	return openapi.Operations{
		openapi.GET("/pets/{id}", p.get),
		openapi.POST("/pets", p.create),
	}
}

func (p *Pets) get(_ context.Context, req *openapi.Request[openapi.NoBody]) (*openapi.Response[Pet], error) {
	pet, ok := p.byID[req.Path["id"].(int64)]
	if !ok {
		return nil, &httpserver.Rejection{Status: http.StatusNotFound, Code: httpserver.CodeNotFound, Message: "no such pet"}
	}
	return &openapi.Response[Pet]{Body: pet}, nil
}

func (p *Pets) create(_ context.Context, req *openapi.Request[Pet]) (*openapi.Response[openapi.NoBody], error) {
	p.byID[int64(len(p.byID)+1)] = req.Body
	return &openapi.Response[openapi.NoBody]{Status: http.StatusCreated}, nil
}

// grants says which operations each service may run, whatever scheme the document names.
type grants map[string][]string

func (g grants) Authorize(_ context.Context, caller securityctx.Principal, op *openapi.Declaration) (bool, error) {
	return slices.Contains(g[caller.ID()], op.Method+" "+op.Path), nil
}

func Example() {
	api := openapi.New([]byte(petsDocument))
	api.Controller(&Pets{byID: map[int64]Pet{1: {Name: "Rex"}}}).Authorizer(grants{"shop": {"POST /pets"}})
	srv, err := httpserver.New(api).
		BearerTokenFunc(func() string { return "s3cret" }, securityctx.System("shop")).
		Build(context.Background())
	if err != nil {
		fmt.Println(err)
		return
	}

	for _, call := range []struct{ method, path, token, body string }{
		{"GET", "/pets/1", "", ""},
		{"GET", "/pets/rex", "", ""},
		{"POST", "/pets", "", `{"name":"Tom"}`},
		{"POST", "/pets", "s3cret", `{"name":"Tom"}`},
		{"POST", "/pets", "s3cret", `{"name":""}`},
		{"GET", "/shops", "s3cret", ""},
	} {
		r := httptest.NewRequest(call.method, "http://localhost"+call.path, strings.NewReader(call.body))
		r.Header.Set("Content-Type", "application/json")
		if call.token != "" {
			r.Header.Set("Authorization", "Bearer "+call.token)
		}
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, r)
		fmt.Println(call.method, call.path, w.Code)
	}
	// Output:
	// GET /pets/1 200
	// GET /pets/rex 400
	// POST /pets 401
	// POST /pets 201
	// POST /pets 400
	// GET /shops 404
}

const mockDocument = `{
	"openapi": "3.1.0",
	"info": {"title": "Pets", "version": "1"},
	"paths": {"/pets/{id}": {"get": {
		"operationId": "getPet",
		"parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "integer"}}],
		"responses": {"200": {"description": "The pet", "content": {
			"application/json": {"schema": {"type": "object", "properties": {"name": {"type": "string"}}}}}}}
	}}}
}`

const mockCases = `
- operation: getPet
  response:
    body: {name: Any pet}
- operation: getPet
  request:
    path: {id: 1}
  response:
    body: {name: Rex}
`

func ExampleLoadCases() {
	files := fstest.MapFS{"pets.yaml": {Data: []byte(mockCases)}}
	cases, err := openapi.LoadCases(context.Background(), files, []byte(mockDocument))
	if err != nil {
		fmt.Println(err)
		return
	}
	api := openapi.New([]byte(mockDocument)).CatchAll(cases.Answer)
	srv, err := httpserver.New(api).Build(context.Background())
	if err != nil {
		fmt.Println(err)
		return
	}

	for _, path := range []string{"/pets/1", "/pets/2"} {
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost"+path, nil))
		fmt.Println(path, w.Code, w.Body)
	}
	// Output:
	// /pets/1 200 {"name":"Rex"}
	// /pets/2 200 {"name":"Any pet"}
}
