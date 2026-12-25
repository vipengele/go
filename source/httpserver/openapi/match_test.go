package openapi

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// matcherOf returns the matcher of documents given as lines of "METHOD path" with an optional
// "open". Operations are secured unless marked so. The operation ID of each is its line.
func matcherOf(t *testing.T, documents ...string) *matcher {
	t.Helper()
	texts := make([]string, len(documents))
	for i, lines := range documents {
		items := map[string][]string{}
		for line := range strings.Lines(lines) {
			fields := strings.Fields(line)
			method, path := fields[0], fields[1]
			template, err := parseTemplate(path)
			if err != nil {
				t.Fatal(err)
			}
			var params []string
			for _, name := range template.names {
				params = append(params, `{"name":"`+name+`","in":"path","required":true,"schema":{}}`)
			}
			member := `"` + strings.ToLower(method) + `":{"operationId":"` + method + " " + path +
				`","parameters":[` + strings.Join(params, ",") + `]`
			if len(fields) == 3 {
				member += `,"security":[]`
			}
			items[path] = append(items[path], member+`}`)
		}
		var paths []string
		for path, members := range items {
			paths = append(paths, `"`+path+`":{"servers":[{"url":"/ignored"}],`+strings.Join(members, ",")+`}`)
		}
		texts[i] = document(`"servers":[{"url":"https://example.com/v1"}],"security":[{"key":[]}],
			"components":{"securitySchemes":{"key":{"type":"apiKey","in":"header","name":"K"}}},
			"paths":{` + strings.Join(paths, ",") + `}`)
	}
	operations, problems := loadStrings(t, texts...)
	if len(problems) != 0 {
		t.Fatal(&ProblemsError{Problems: problems})
	}
	m, err := newMatcher(operations)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMatch(t *testing.T) {
	const pets = "GET /pets open\nPOST /pets\nGET /pets/mine\nGET /pets/{id} open\nPOST /pets/{id}\nDELETE /pets/{id}"
	const overlapping = "GET /a/{x}\nGET /{y}/b open"
	type params = map[string]string
	tests := []struct {
		name      string
		documents []string
		request   string // method and target
		want      string // operation ID, "405 allowed methods" or "404"
		open      bool
		params    params
	}{
		{"literal path", []string{pets}, "GET /pets", "GET /pets", true, nil},
		{"method", []string{pets}, "POST /pets", "POST /pets", false, nil},
		{"parameter", []string{pets}, "GET /pets/7", "GET /pets/{id}", true, params{"id": "7"}},
		{"literal beside a parameter", []string{pets}, "GET /pets/mine", "GET /pets/mine", false, nil},
		{"method of a literal beside a parameter", []string{pets}, "POST /pets/mine", "405 GET HEAD", false, nil},
		{"method not declared", []string{pets}, "PUT /pets/7", "405 DELETE GET HEAD POST", false, nil},
		{"method case", []string{pets}, "get /pets", "405 GET HEAD POST", false, nil},
		{"unknown path", []string{pets}, "GET /dogs", "404", false, nil},
		{"server url", []string{pets}, "GET /v1/pets", "404", false, nil},
		{"absolute target", []string{pets}, "GET http://other.example/pets", "GET /pets", true, nil},

		{"HEAD of a secured GET", []string{pets}, "HEAD /pets/mine", "GET /pets/mine", false, nil},
		{"HEAD of an open GET", []string{pets}, "HEAD /pets/7", "GET /pets/{id}", true, params{"id": "7"}},
		{"HEAD without GET", []string{"POST /a"}, "HEAD /a", "405 POST", false, nil},
		{"HEAD declared", []string{"GET /a open\nHEAD /a"}, "HEAD /a", "HEAD /a", false, nil},
		{"HEAD declared by another document", []string{"GET /a open", "HEAD /a"}, "HEAD /a", "HEAD /a", false, nil},

		{"trailing slash", []string{pets}, "GET /pets/", "404", false, nil},
		{"trailing slash after a parameter", []string{pets}, "GET /pets/7/", "404", false, nil},
		{"trailing slash declared", []string{"GET /a open\nGET /a/"}, "GET /a/", "GET /a/", false, nil},
		{"escaped slash", []string{pets}, "GET /pets/a%2Fb", "GET /pets/{id}", true, params{"id": "a%2Fb"}},
		{"escaped slash before a literal", []string{pets}, "GET /pets%2Fmine", "404", false, nil},
		{"escaped literal", []string{pets}, "GET /pets/%6Dine", "GET /pets/{id}", true, params{"id": "%6Dine"}},
		{"escaped dots", []string{pets}, "GET /pets/%2e%2e", "GET /pets/{id}", true, params{"id": "%2e%2e"}},
		{"dots", []string{pets}, "GET /pets/..", "GET /pets/{id}", true, params{"id": ".."}},
		{"dots before a literal", []string{pets}, "GET /pets/x/../mine", "404", false, nil},
		{"empty segment", []string{pets}, "GET //pets", "404", false, nil},
		{"empty segment before a literal", []string{pets}, "GET /pets//mine", "404", false, nil},
		{"value that splits an escape", []string{"GET /{x}F open\nGET /{x} open"}, "GET /a%2F", "404", false, nil},

		{"first literal of overlapping paths", []string{overlapping}, "GET /a/b", "GET /a/{x}", false, params{"x": "b"}},
		{"second of overlapping paths", []string{overlapping}, "GET /c/b", "GET /{y}/b", true, params{"y": "c"}},
		{"overlapping paths of two documents", []string{"GET /{y}/b open", "GET /a/{x}"}, "GET /a/b", "GET /a/{x}", false, params{"x": "b"}},
		{"literal in the middle", []string{"GET /a/{x}/c open\nGET /a/b/{y}"}, "GET /a/b/c", "GET /a/b/{y}", false, params{"y": "c"}},
		{"literal at the end", []string{"GET /{x}/{y} open\nGET /{z}/b"}, "GET /a/b", "GET /{z}/b", false, params{"z": "a"}},
		{"a path that fails later is passed over", []string{"GET /a/{x}/c\nGET /{y}/b/d"}, "GET /a/b/d", "GET /{y}/b/d", false, params{"y": "a"}},
		{"literal before more parameters", []string{"GET /{a}/b/c open\nGET /a/{x}/{y}"}, "GET /a/b/c", "GET /a/{x}/{y}", false, params{"x": "b", "y": "c"}},
		{"prefix beside a parameter", []string{"GET /{x} open\nGET /v{x}"}, "GET /v1", "GET /v{x}", false, params{"x": "1"}},
		{"suffix beside a parameter", []string{"GET /{x} open\nGET /{x}.json"}, "GET /a.json", "GET /{x}.json", false, params{"x": "a"}},
		{"literal beside a suffix", []string{"GET /{x}.json open\nGET /a.json"}, "GET /a.json", "GET /a.json", false, nil},

		{"literal of unreserved characters and delimiters", []string{"GET /a~._-:@!$&'()*+,;= open"}, "GET /a~._-:@!$&'()*+,;=", "GET /a~._-:@!$&'()*+,;=", true, nil},
		{"literal written escaped", []string{"GET /caf%C3%A9/a%20b/%25 open"}, "GET /caf%C3%A9/a%20b/%25", "GET /caf%C3%A9/a%20b/%25", true, nil},
		{"literal written escaped, sent raw", []string{"GET /caf%C3%A9 open"}, "GET /café", "GET /caf%C3%A9", true, nil},
		{"literals are not patterns", []string{"GET /a.c open\nGET /(x%7Cy)+"}, "GET /abc", "404", false, nil},
		{"parameter names are not patterns", []string{"GET /{.+} open"}, "GET /a/b", "404", false, nil},
		{"parameter name of its own document", []string{"GET /a/{x}", "POST /a/{y} open"}, "POST /a/1", "POST /a/{y}", true, params{"y": "1"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			method, target, _ := strings.Cut(test.request, " ")
			result := matcherOf(t, test.documents...).match(method, httptest.NewRequest(http.MethodGet, target, nil).URL)

			got := "404"
			switch {
			case result.operation != nil:
				got = result.operation.spec.OperationID
			case result.declared:
				got = "405 " + strings.Join(result.allow, " ")
			}
			if got != test.want {
				t.Errorf("match = %s, want %s", got, test.want)
			}
			if open := result.operation != nil && result.operation.security.open; open != test.open {
				t.Errorf("open = %t, want %t", open, test.open)
			}
			if !maps.Equal(result.params, test.params) {
				t.Errorf("params = %v, want %v", result.params, test.params)
			}
		})
	}
}

func TestMatchIgnoresOrder(t *testing.T) {
	lines := []string{"GET /a/b", "GET /a/{x}", "GET /{y}/b", "GET /{y}/{x}"}
	reversed := slices.Clone(lines)
	slices.Reverse(reversed)
	for _, documents := range [][]string{lines, reversed, {strings.Join(lines, "\n")}} {
		m := matcherOf(t, documents...)
		for target, want := range map[string]string{
			"/a/b": "GET /a/b", "/a/c": "GET /a/{x}", "/c/b": "GET /{y}/b", "/c/d": "GET /{y}/{x}",
		} {
			result := m.match(http.MethodGet, httptest.NewRequest(http.MethodGet, target, nil).URL)
			if result.operation == nil || result.operation.spec.OperationID != want {
				t.Errorf("%v: %s matches %+v, want %s", documents, target, result.operation, want)
			}
		}
	}
}

// The spelling a refusal names keeps the delimiters a client sends unescaped.
func TestParseTemplateNamesTheEscapedLiteral(t *testing.T) {
	const want = `"/caf%C3%A9%20(1)%25"`
	if _, err := parseTemplate("/café (1)%"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("parseTemplate error = %v, want it to name %s", err, want)
	}
}

func TestParseTemplateRefuses(t *testing.T) {
	for _, path := range []string{
		"/{", "/}", "/{a", "/a}", "/{a{b}}", "/{}", "/{a:.*}", "/{a:}", "/{a*}", "/{a}/{a}",
		"/café", "/a b", "/a|b", "/a?b", "/a#b", "/%", "/%2", "/%zz", "/{a}/é", "/é/{a}",
	} {
		if template, err := parseTemplate(path); err == nil {
			t.Errorf("parseTemplate(%q) = %+v, want an error", path, template)
		}
	}
}
