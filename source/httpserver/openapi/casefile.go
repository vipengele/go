package openapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// ProblemInvalidCaseFile is a file of mock cases that cannot be read, or is not written as one.
const ProblemInvalidCaseFile ProblemKind = "invalid_case_file"

// mockCase is one case of a file.
type mockCase struct {
	file          string
	line          int
	operation     string // the operationId
	operationLine int
	path, query   []caseParameter // the values the request names, in the order of the file
	body          caseBody        // of the request
	response      caseResponse
}

// caseParameter is the value a case names for one parameter.
type caseParameter struct {
	name  string
	items []string // the texts as written, one for a value that is not a list
	line  int
}

// caseBody is the body of a request or a response. A null body is present, with the value nil.
type caseBody struct {
	value   any // map[string]any, []any, json.Number, string, bool or nil
	present bool
	line    int
}

// caseResponse is the answer of a case. The lines of what a file leaves out are that of the response.
type caseResponse struct {
	line       int
	status     int
	statusLine int
	header     http.Header
	headerLine int
	body       caseBody
}

// caseProblem returns a problem of a file of cases. The line is left out of the message when it is 0.
func caseProblem(kind ProblemKind, file string, line int, message string) Problem {
	if line > 0 {
		file += ":" + strconv.Itoa(line)
	}
	return Problem{Kind: kind, Document: -1, Message: file + ": " + message}
}

// readCases returns the cases of every .yaml and .yml file of files, in the order of fs.WalkDir, and
// every problem of form. A case with a problem is not among those returned. A file or directory below
// the root whose name begins with a dot is not read: a volume mounted from a Kubernetes ConfigMap or
// Secret holds a second copy of each file under such names.
//
// A symbolic link to a directory is walked under the name of the link, which is how such a volume holds a
// subdirectory. One met inside such a walk is a problem and is not followed, so that links that form a
// cycle end.
func readCases(files fs.FS) ([]*mockCase, []Problem) {
	r := &caseReader{}
	following := false
	var visit fs.WalkDirFunc
	visit = func(name string, entry fs.DirEntry, err error) error {
		// SkipDir for what is not a directory would skip the rest of its parent. The root is named ".".
		if name != "." && strings.HasPrefix(path.Base(name), ".") {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		r.file = name
		var target fs.FileInfo // of a symbolic link
		if err == nil && entry.Type()&fs.ModeSymlink != 0 {
			target, err = fs.Stat(files, name)
		}
		switch extension := path.Ext(name); {
		case err != nil:
			r.report(0, "cannot be read: %v", err)
		case target != nil && target.IsDir():
			if following {
				r.report(0, "cannot be read: a link to a directory inside a linked directory is not followed")
				break
			}
			following = true
			_ = fs.WalkDir(files, name, visit)
			following = false
		case !entry.IsDir() && (extension == ".yaml" || extension == ".yml"):
			data, err := fs.ReadFile(files, name)
			if err != nil {
				r.report(0, "cannot be read: %v", err)
				break
			}
			r.read(data)
		}
		return nil
	}
	// visit handles every error itself, so WalkDir returns none.
	_ = fs.WalkDir(files, ".", visit)
	return r.cases, r.problems
}

// caseReader reads the files. Its methods that take a node report what is wrong with it.
type caseReader struct {
	file     string
	cases    []*mockCase
	problems []Problem
	// faults counts the problems met, those of a value already reported included.
	faults int
	// values holds each node that is converted, so that one that aliases repeat is converted and reported
	// once. A node is nil there while it is converted, which is how an alias that contains itself is found.
	values map[*yaml.Node]*converted
}

type converted struct {
	value  any
	faulty bool
}

func (r *caseReader) report(line int, format string, args ...any) {
	r.faults++
	r.problems = append(r.problems, caseProblem(ProblemInvalidCaseFile, r.file, line, fmt.Sprintf(format, args...)))
}

// read adds the cases of the current file.
func (r *caseReader) read(data []byte) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document, second yaml.Node
	err := decoder.Decode(&document)
	if err == nil {
		r.values = map[*yaml.Node]*converted{}
		r.list(document.Content[0])
		if err = decoder.Decode(&second); err == nil {
			r.report(second.Line, "holds a second YAML document")
		}
	}
	var syntax *yaml.LoadError
	switch {
	case err == nil || errors.Is(err, io.EOF):
	case errors.As(err, &syntax):
		r.report(syntax.Mark.Line, "%s", syntax.Message)
	default:
		r.report(0, "%v", err)
	}
}

func (r *caseReader) list(node *yaml.Node) {
	// A document of nothing but its start marker is empty.
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" && node.Value == "" {
		return
	}
	items := resolveAlias(node)
	if !isList(items) {
		r.report(node.Line, "the file is not a list of cases")
		return
	}
	for _, item := range items.Content {
		faults := r.faults
		c := r.readCase(item)
		if r.faults == faults {
			r.cases = append(r.cases, c)
		}
	}
}

func (r *caseReader) readCase(node *yaml.Node) *mockCase {
	c := &mockCase{file: r.file, line: node.Line}
	var named, answered bool
	r.members(node, "a case", func(key string, keyLine int, value *yaml.Node) {
		switch key {
		case "operation":
			named = true
			c.operation, c.operationLine = r.text(value, "operation"), value.Line
		case "request":
			r.request(value, c)
		case "response":
			answered = true
			c.response = r.response(value)
		default:
			r.report(keyLine, "a case has no key %q", key)
		}
	})
	if resolveAlias(node).Kind == yaml.MappingNode {
		if !named {
			r.report(node.Line, "the case names no operation")
		}
		if !answered {
			r.report(node.Line, "the case has no response")
		}
	}
	return c
}

func (r *caseReader) request(node *yaml.Node, c *mockCase) {
	r.members(node, "request", func(key string, keyLine int, value *yaml.Node) {
		switch key {
		case "path":
			c.path = r.parameters(value, key)
		case "query":
			c.query = r.parameters(value, key)
		case "body":
			c.body = r.body(value)
		default:
			r.report(keyLine, "request has no key %q", key)
		}
	})
}

func (r *caseReader) response(node *yaml.Node) caseResponse {
	response := caseResponse{
		line: node.Line, status: http.StatusOK, statusLine: node.Line,
		header: http.Header{}, headerLine: node.Line,
	}
	r.members(node, "response", func(key string, keyLine int, value *yaml.Node) {
		switch key {
		case "status":
			response.statusLine = value.Line
			faults := r.faults
			number, _ := r.value(value).(json.Number)
			status, err := strconv.Atoi(number.String())
			if err != nil && r.faults == faults {
				r.report(value.Line, "status is not an integer")
			}
			response.status = status
		case "headers":
			response.headerLine = value.Line
			r.headers(value, response.header)
		case "body":
			response.body = r.body(value)
		default:
			r.report(keyLine, "response has no key %q", key)
		}
	})
	return response
}

func (r *caseReader) body(node *yaml.Node) caseBody {
	return caseBody{value: r.value(node), present: true, line: node.Line}
}

func (r *caseReader) headers(node *yaml.Node, header http.Header) {
	seen := map[string]bool{}
	r.members(node, "headers", func(name string, keyLine int, value *yaml.Node) {
		canonical := http.CanonicalHeaderKey(name)
		if seen[canonical] {
			r.report(keyLine, "the header %q is repeated: case does not tell names apart", name)
		}
		seen[canonical] = true
		values := []*yaml.Node{value}
		if list := resolveAlias(value); isList(list) {
			values = list.Content
		}
		for _, item := range values {
			header.Add(name, r.text(item, "the header "+name))
		}
	})
}

func (r *caseReader) parameters(node *yaml.Node, in string) []caseParameter {
	var parameters []caseParameter
	r.members(node, in, func(name string, _ int, value *yaml.Node) {
		values := []*yaml.Node{value}
		if list := resolveAlias(value); isList(list) {
			values = list.Content
		}
		p := caseParameter{name: name, items: make([]string, 0, len(values)), line: value.Line}
		for _, item := range values {
			faults := r.faults
			switch r.value(item).(type) {
			case string, json.Number, bool:
				p.items = append(p.items, resolveAlias(item).Value)
			default:
				if r.faults == faults {
					r.report(item.Line, "the %s parameter %s is not a value or a list of values", in, name)
				}
			}
		}
		parameters = append(parameters, p)
	})
	return parameters
}

// text returns the string of a node that has to be one.
func (r *caseReader) text(node *yaml.Node, what string) string {
	faults := r.faults
	text, ok := r.value(node).(string)
	if !ok && r.faults == faults {
		r.report(node.Line, "%s is not text", what)
	}
	return text
}

// members calls member for each key of the mapping that node has to be. A key that is not text, a merge
// key and a repeated key are problems, and are not passed on.
func (r *caseReader) members(node *yaml.Node, what string, member func(key string, line int, value *yaml.Node)) {
	mapping := resolveAlias(node)
	if mapping.Kind != yaml.MappingNode || mapping.Tag != "!!map" && mapping.Tag != "!" {
		r.report(node.Line, "%s is not a mapping", what)
		return
	}
	seen := map[string]bool{}
	for pair := range slices.Chunk(mapping.Content, 2) {
		key, line := resolveAlias(pair[0]), pair[0].Line
		switch {
		case key.Tag == "!!merge":
			r.report(line, "merge keys (<<) are not supported")
		case key.Kind != yaml.ScalarNode || key.Tag != "!!str" && key.Tag != "!!timestamp" && key.Tag != "!":
			r.report(line, "a key is not text")
		case seen[key.Value]:
			r.report(line, "the key %q is repeated", key.Value)
		default:
			seen[key.Value] = true
			member(key.Value, line, pair[1])
		}
	}
}

// value returns node as decoded JSON, its values as written.
func (r *caseReader) value(node *yaml.Node) any {
	target := resolveAlias(node)
	done, met := r.values[target]
	switch {
	case !met:
		r.values[target] = nil
		faults := r.faults
		value := r.convert(target)
		done = &converted{value: value, faulty: r.faults != faults}
		r.values[target] = done
	case done == nil:
		r.report(node.Line, "the alias *%s contains itself", node.Value)
		return nil
	case done.faulty:
		r.faults++
	}
	return done.value
}

func (r *caseReader) convert(node *yaml.Node) any {
	switch {
	case node.Kind == yaml.MappingNode:
		object := map[string]any{}
		r.members(node, "the value", func(key string, _ int, value *yaml.Node) {
			object[key] = r.value(value)
		})
		return object
	case isList(node):
		list := make([]any, len(node.Content))
		for i, item := range node.Content {
			list[i] = r.value(item)
		}
		return list
	case node.Kind == yaml.ScalarNode:
		return r.scalar(node)
	}
	r.report(node.Line, "the tag %s is not one JSON can hold", node.Tag)
	return nil
}

func (r *caseReader) scalar(node *yaml.Node) any {
	text := node.Value
	switch node.Tag {
	case "!!str":
		// A plain number too large for YAML resolves as a string.
		if node.Style == 0 && isNumber(text) {
			return json.Number(text)
		}
		return text
	case "!!timestamp", "!!merge", "!":
		return text
	case "!!int", "!!float":
		if isNumber(text) {
			return json.Number(text)
		}
		r.report(node.Line, "%q is not a number as JSON writes one", text)
	case "!!bool":
		switch text {
		case "true", "True", "TRUE":
			return true
		case "false", "False", "FALSE":
			return false
		}
		r.report(node.Line, "%q is not a boolean", text)
	case "!!null":
		switch text {
		case "", "~", "null", "Null", "NULL":
			return nil
		}
		r.report(node.Line, "%q is not null", text)
	default:
		r.report(node.Line, "the tag %s is not one JSON can hold", node.Tag)
	}
	return nil
}

// resolveAlias returns the node an alias stands for, and any other node itself.
func resolveAlias(node *yaml.Node) *yaml.Node {
	for node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	return node
}

// isList reports whether node is a sequence without a tag that makes it something else.
func isList(node *yaml.Node) bool {
	return node.Kind == yaml.SequenceNode && (node.Tag == "!!seq" || node.Tag == "!")
}
