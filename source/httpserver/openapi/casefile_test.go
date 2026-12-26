package openapi

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

func caseFiles(files map[string]string) fstest.MapFS {
	result := fstest.MapFS{}
	for name, text := range files {
		result[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return result
}

// wantProblems checks that each problem is of a file of cases and begins with the text wanted of it.
func wantProblems(t *testing.T, problems []Problem, want ...string) {
	t.Helper()
	if len(problems) != len(want) {
		t.Fatalf("got %d problems, want %d: %v", len(problems), len(want), problems)
	}
	for i, problem := range problems {
		if problem.Kind != ProblemInvalidCaseFile || problem.Document != -1 || !strings.HasPrefix(problem.Message, want[i]) {
			t.Errorf("problem %d is %+v, want a message beginning %q", i, problem, want[i])
		}
	}
}

func TestCaseFilesAreReadAtAnyDepthInWalkOrder(t *testing.T) {
	one := "- {operation: %, response: {}}\n"
	named := func(name string) string { return strings.Replace(one, "%", name, 1) }
	cases, problems := readCases(caseFiles(map[string]string{
		"z.yml":          named("last"),
		"a.yaml":         named("first"),
		"b/c/d.yaml":     named("nested"),
		"notes.txt":      "not: [yaml",
		"a.yaml.bak":     "not: [yaml",
		"empty.yaml":     "",
		"comments.yaml":  "# nothing yet\n",
		"marker.yaml":    "---\n",
		"nothing.yaml":   "[]\n",
		"dir.yaml/e.yml": named("inside"),
	}))
	wantProblems(t, problems)
	var got []string
	for _, c := range cases {
		got = append(got, c.file+" "+c.operation)
	}
	want := []string{"a.yaml first", "b/c/d.yaml nested", "dir.yaml/e.yml inside", "z.yml last"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestHiddenFilesAndDirectoriesHoldNoCases(t *testing.T) {
	one := "- {operation: x, response: {}}\n"
	files := caseFiles(map[string]string{
		"pets.yaml": one, ".pets.yaml": one, "..2026/pets.yaml": one,
		"sub/.hidden.yml": one, "sub/.hidden/pets.yaml": one, ".denied/pets.yaml": one,
	})
	cases, problems := readCases(deniedFiles{files, map[string]bool{".denied": true}})
	wantProblems(t, problems)
	if len(cases) != 1 || cases[0].file != "pets.yaml" {
		t.Errorf("want the case of pets.yaml alone, got %v", cases)
	}
}

// A volume mounted from a Kubernetes ConfigMap or Secret holds each file in a hidden directory, and
// names it through symbolic links.
func TestEachFileOfAMountedVolumeIsReadOnce(t *testing.T) {
	root := t.TempDir()
	data := "..2026_12_26.123"
	if err := os.Mkdir(filepath.Join(root, data), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, data, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pets.yaml", "sub/pets.yaml"} {
		writeCase(t, filepath.Join(root, data, name))
	}
	symlinks(t, root, map[string]string{"..data": data, "pets.yaml": "..data/pets.yaml", "sub": "..data/sub"})
	cases, problems := readCases(os.DirFS(root))
	wantProblems(t, problems)
	if got, want := filesOf(cases), []string{"pets.yaml", "sub/pets.yaml"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got the cases of %q, want %q", got, want)
	}
}

func TestALinkThatCannotBeFollowedIsAProblem(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeCase(t, filepath.Join(root, "sub", "pets.yaml"))
	writeCase(t, filepath.Join(root, "z.yaml"))
	symlinks(t, root, map[string]string{"gone": "nowhere", "sub/self": "."})
	cases, problems := readCases(os.DirFS(root))
	wantProblems(t, problems, "gone: cannot be read:", "sub/self/self: cannot be read:")
	if got, want := filesOf(cases), []string{"sub/pets.yaml", "sub/self/pets.yaml", "z.yaml"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got the cases of %q, want %q", got, want)
	}
}

func writeCase(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(name, []byte("- {operation: x, response: {}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// symlinks makes each link below root, named by its key, to its target.
func symlinks(t *testing.T, root string, links map[string]string) {
	t.Helper()
	for link, target := range links {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
}

func filesOf(cases []*mockCase) []string {
	var files []string
	for _, c := range cases {
		files = append(files, c.file)
	}
	return files
}

func TestACaseHoldsItsValuesAndTheirLines(t *testing.T) {
	cases, problems := readCases(caseFiles(map[string]string{"a.yaml": `- operation: getIssue
  request:
    path: {number: 131}
    query:
      status: [ready, "held", True]
      since: 2026-01-02
    body: {parent: {repository: acme/shop}}
  response:
    status: 201
    headers:
      cache-control: no-cache
      Vary: [Accept, Origin]
    body: {number: 131, title: Serve mock data}
- operation: listIssues
  response:
    body: null
`}))
	wantProblems(t, problems)
	want := []*mockCase{
		{
			file: "a.yaml", line: 1, operation: "getIssue", operationLine: 1,
			path: []caseParameter{{name: "number", items: []string{"131"}, line: 3}},
			query: []caseParameter{
				{name: "status", items: []string{"ready", "held", "True"}, line: 5},
				{name: "since", items: []string{"2026-01-02"}, line: 6},
			},
			body: caseBody{value: map[string]any{"parent": map[string]any{"repository": "acme/shop"}}, present: true, line: 7},
			response: caseResponse{
				line: 9, status: 201, statusLine: 9, headerLine: 11,
				header: http.Header{"Cache-Control": {"no-cache"}, "Vary": {"Accept", "Origin"}},
				body:   caseBody{value: map[string]any{"number": json.Number("131"), "title": "Serve mock data"}, present: true, line: 13},
			},
		},
		{
			file: "a.yaml", line: 14, operation: "listIssues", operationLine: 14,
			response: caseResponse{
				line: 16, status: 200, statusLine: 16, headerLine: 16, header: http.Header{},
				body: caseBody{present: true, line: 16},
			},
		},
	}
	if !reflect.DeepEqual(cases, want) {
		for _, c := range cases {
			t.Errorf("got %+v", *c)
		}
	}
}

func TestBodyValuesAreTakenAsWritten(t *testing.T) {
	for written, want := range map[string]any{
		"2026-01-02":                     "2026-01-02",
		"2026-01-02T03:04:05Z":           "2026-01-02T03:04:05Z",
		"'0123'":                         "0123",
		`"null"`:                         "null",
		"!!str 5":                        "5",
		"! 12":                           "12",
		"yes":                            "yes",
		"<<":                             "<<",
		"0":                              json.Number("0"),
		"-0":                             json.Number("-0"),
		"1.50":                           json.Number("1.50"),
		"1e5":                            json.Number("1e5"),
		"1e400":                          json.Number("1e400"),
		"123456789012345678901234567890": json.Number("123456789012345678901234567890"),
		"True":                           true,
		"false":                          false,
		"~":                              nil,
		"":                               nil,
		"{}":                             map[string]any{},
		"[]":                             []any{},
		"{2026-01-02: [1, {a: b}]}":      map[string]any{"2026-01-02": []any{json.Number("1"), map[string]any{"a": "b"}}},
		"{'<<': 1}":                      map[string]any{"<<": json.Number("1")},
		"[&x {a: b}, *x, &y c, {*y : *y}]": []any{
			map[string]any{"a": "b"}, map[string]any{"a": "b"}, "c", map[string]any{"c": "c"},
		},
	} {
		cases, problems := readCases(caseFiles(map[string]string{
			"a.yaml": "- operation: x\n  response:\n    body: " + written + "\n",
		}))
		if len(problems) != 0 || len(cases) != 1 {
			t.Errorf("%q: problems %v", written, problems)
			continue
		}
		if body := cases[0].response.body; !body.present || !reflect.DeepEqual(body.value, want) {
			t.Errorf("%q: got %#v, want %#v", written, body.value, want)
		}
		if cases[0].body.present {
			t.Errorf("%q: the request has a body", written)
		}
	}
}

func TestAnAliasStandsForAWholePartOfACase(t *testing.T) {
	cases, problems := readCases(caseFiles(map[string]string{"a.yaml": `- &first
  operation: x
  request: {query: {a: &list [b, &c c]}}
  response: &answer {headers: {X-A: *list, X-C: *c}}
- *first
- {operation: y, response: *answer}
`}))
	wantProblems(t, problems)
	if len(cases) != 3 || !reflect.DeepEqual(cases[1].query[0].items, []string{"b", "c"}) ||
		!reflect.DeepEqual(cases[2].response.header, http.Header{"X-A": {"b", "c"}, "X-C": {"c"}}) {
		t.Fatalf("got %d cases: %v", len(cases), cases)
	}
}

func TestWhatACaseFileMayNotHoldIsAProblemWithItsLine(t *testing.T) {
	const start = "- operation: x\n  response:\n    body: "
	for name, test := range map[string]struct {
		text string
		want []string
	}{
		"not a list":                  {"operation: x\n", []string{"1: the file is not a list"}},
		"a scalar file":               {"null\n", []string{"1: the file is not a list"}},
		"a tagged list":               {"!!set []\n", []string{"1: the file is not a list"}},
		"a second document":           {"[]\n---\n[]\n", []string{"2: holds a second YAML document"}},
		"a syntax error":              {"- a\n  b: [\n", []string{"2: "}},
		"a later syntax error":        {"[]\n---\n{\n", []string{"4: "}},
		"an unknown anchor":           {"- *nope\n", []string{"1: unknown anchor"}},
		"a case not a mapping":        {"- x\n", []string{"1: a case is not a mapping"}},
		"no operation, no response":   {"- {}\n", []string{"1: the case names no operation", "1: the case has no response"}},
		"an operation not text":       {"- {operation: 5, response: {}}\n", []string{"1: operation is not text"}},
		"an unknown case key":         {"- operation: x\n  response: {}\n  extra: 1\n", []string{`3: a case has no key "extra"`}},
		"an unknown request key":      {"- {operation: x, response: {}, request: {header: {}}}\n", []string{`1: request has no key "header"`}},
		"an unknown response key":     {"- {operation: x, response: {code: 1}}\n", []string{`1: response has no key "code"`}},
		"a null request":              {"- {operation: x, response: {}, request: }\n", []string{"1: request is not a mapping"}},
		"a null response":             {"- operation: x\n  response:\n", []string{"2: response is not a mapping"}},
		"a repeated case key":         {"- operation: x\n  operation: y\n  response: {}\n", []string{`2: the key "operation" is repeated`}},
		"a repeated key in a body":    {start + "{a: [{b: 1,\n      b: 2}]}\n", []string{`4: the key "b" is repeated`}},
		"a repeated parameter":        {"- {operation: x, response: {}, request: {query: {a: 1, a: 2}}}\n", []string{`1: the key "a" is repeated`}},
		"a header repeated in case":   {"- {operation: x, response: {headers: {a: b, A: c}}}\n", []string{`1: the header "A" is repeated`}},
		"a merge key":                 {"- &a {operation: x, response: {}}\n- <<: *a\n  operation: y\n  response: {}\n", []string{"2: merge keys (<<)"}},
		"a number key":                {start + "{1: a}\n", []string{"3: a key is not text"}},
		"a list key":                  {start + "{[a]: a}\n", []string{"3: a key is not text"}},
		"infinity":                    {start + ".inf\n", []string{`3: ".inf" is not a number`}},
		"not a number":                {start + ".NaN\n", []string{`3: ".NaN" is not a number`}},
		"an octal number":             {start + "0123\n", []string{`3: "0123" is not a number`}},
		"a hexadecimal number":        {start + "0x1f\n", []string{`3: "0x1f" is not a number`}},
		"a number with a sign":        {start + "+5\n", []string{`3: "+5" is not a number`}},
		"a number without a zero":     {start + ".5\n", []string{`3: ".5" is not a number`}},
		"a number with separators":    {start + "1_000\n", []string{`3: "1_000" is not a number`}},
		"a tagged wrong integer":      {start + "!!int abc\n", []string{`3: "abc" is not a number`}},
		"a tagged wrong boolean":      {start + "!!bool abc\n", []string{`3: "abc" is not a boolean`}},
		"a tagged wrong null":         {start + "!!null abc\n", []string{`3: "abc" is not null`}},
		"binary":                      {start + "!!binary aGk=\n", []string{"3: the tag !!binary"}},
		"an own tag on a mapping":     {start + "!x {}\n", []string{"3: the value is not a mapping"}},
		"an own tag on a list":        {start + "!x []\n", []string{"3: the tag !x"}},
		"a list that holds itself":    {start + "&a [*a]\n", []string{"3: the alias *a contains itself"}},
		"a mapping that holds itself": {start + "&a {b: [*a]}\n", []string{"3: the alias *a contains itself"}},
		"a case that holds itself":    {"- &c\n  operation: x\n  response: {body: *c}\n", []string{"3: the alias *c contains itself"}},
		"a status of text":            {"- {operation: x, response: {status: '200'}}\n", []string{"1: status is not an integer"}},
		"a status with a fraction":    {"- {operation: x, response: {status: 200.0}}\n", []string{"1: status is not an integer"}},
		"a status that is octal":      {"- {operation: x, response: {status: 0310}}\n", []string{`1: "0310" is not a number`}},
		"a header of a number":        {"- {operation: x, response: {headers: {A: 1}}}\n", []string{"1: the header A is not text"}},
		"a header of a nested list":   {"- {operation: x, response: {headers: {A: [[b]]}}}\n", []string{"1: the header A is not text"}},
		"headers not a mapping":       {"- {operation: x, response: {headers: [a]}}\n", []string{"1: headers is not a mapping"}},
		"a path not a mapping":        {"- {operation: x, response: {}, request: {path: a}}\n", []string{"1: path is not a mapping"}},
		"a null parameter":            {"- {operation: x, response: {}, request: {path: {a: }}}\n", []string{"1: the path parameter a is not a value"}},
		"a parameter of a mapping":    {"- {operation: x, response: {}, request: {query: {a: {}}}}\n", []string{"1: the query parameter a is not a value"}},
		"a parameter of nested list":  {"- {operation: x, response: {}, request: {query: {a: [[b]]}}}\n", []string{"1: the query parameter a is not a value"}},
		"a parameter not as JSON":     {"- {operation: x, response: {}, request: {path: {a: 007}}}\n", []string{`1: "007" is not a number`}},
	} {
		t.Run(name, func(t *testing.T) {
			cases, problems := readCases(caseFiles(map[string]string{"a.yaml": test.text}))
			want := make([]string, len(test.want))
			for i, message := range test.want {
				want[i] = "a.yaml:" + message
			}
			wantProblems(t, problems, want...)
			for _, c := range cases {
				if c.operation != "x" || name != "a merge key" {
					t.Errorf("a case with a problem is returned: %+v", *c)
				}
			}
		})
	}
}

func TestEveryProblemOfEveryFileIsListed(t *testing.T) {
	cases, problems := readCases(caseFiles(map[string]string{
		"a.yaml": "- [\n",
		"b.yaml": "- {operation: x, response: {body: &bad .inf}}\n- {operation: y, response: {body: *bad}}\n" +
			"- {operation: z, response: {}}\n- {response: {status: x}}\n",
	}))
	wantProblems(t, problems, "a.yaml:", `b.yaml:1: ".inf"`, "b.yaml:4: status", "b.yaml:4: the case names no operation")
	if len(cases) != 1 || cases[0].operation != "z" {
		t.Errorf("want the case without a problem alone, got %v", cases)
	}
}

// deniedFiles fails to open the names it holds.
type deniedFiles struct {
	fstest.MapFS
	names map[string]bool
}

func (u deniedFiles) Open(name string) (fs.File, error) {
	if u.names[name] {
		return nil, errors.New("denied")
	}
	return u.MapFS.Open(name)
}

func (u deniedFiles) ReadFile(name string) ([]byte, error) {
	if u.names[name] {
		return nil, errors.New("denied")
	}
	return u.MapFS.ReadFile(name)
}

func (u deniedFiles) ReadDir(name string) ([]fs.DirEntry, error) {
	if u.names[name] {
		return nil, errors.New("denied")
	}
	return u.MapFS.ReadDir(name)
}

func TestWhatCannotBeReadIsAProblemAndTheRestIsRead(t *testing.T) {
	files := caseFiles(map[string]string{
		"a.yaml": "[]", "b/c.yaml": "[]", "d.yaml": "- {operation: x, response: {}}\n",
	})
	cases, problems := readCases(deniedFiles{files, map[string]bool{"a.yaml": true, "b": true}})
	wantProblems(t, problems, "a.yaml: cannot be read: denied", "b: cannot be read: denied")
	if len(cases) != 1 {
		t.Errorf("got %d cases, want 1", len(cases))
	}
}
