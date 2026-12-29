package openapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

// ProblemKind names what is wrong with the documents, the operations listed for them or the mock cases.
type ProblemKind string

const (
	// ProblemInvalidDocument is a document that is not JSON, not OpenAPI 3.1 or breaks its rules.
	ProblemInvalidDocument ProblemKind = "invalid_document"
	// ProblemDuplicateOperation is a method and path that two documents declare. The names of path
	// parameters do not tell paths apart.
	ProblemDuplicateOperation ProblemKind = "duplicate_operation"
	// ProblemDynamicRef is a use of the unsupported keyword $dynamicRef.
	ProblemDynamicRef ProblemKind = "dynamic_ref"
	// ProblemExternalRef is a $ref that leaves its document.
	ProblemExternalRef ProblemKind = "external_ref"
	// ProblemReservedPath is a declaration of /livez or /readyz.
	ProblemReservedPath ProblemKind = "reserved_path"
	// ProblemInvalidSchema is a schema that does not compile.
	ProblemInvalidSchema ProblemKind = "invalid_schema"
	// ProblemUnsupportedStyle is a parameter serialised in an unsupported way.
	ProblemUnsupportedStyle ProblemKind = "unsupported_style"
	// ProblemUnboundedSchema is a schema of a request that leaves the length of a string, of an array or of
	// the names patternProperties matches open. API.AllowUnboundedSchemas has such a document accepted.
	ProblemUnboundedSchema ProblemKind = "unbounded_schema"
	// ProblemMissingHandler is a declared operation without a handler.
	ProblemMissingHandler ProblemKind = "missing_handler"
	// ProblemUnknownOperation is a handler or a mock case for an operation no document declares.
	ProblemUnknownOperation ProblemKind = "unknown_operation"
	// ProblemDuplicateHandler is a second handler for one operation.
	ProblemDuplicateHandler ProblemKind = "duplicate_handler"
	// ProblemSharedOperationID is a mock case for an operationId that two documents declare.
	ProblemSharedOperationID ProblemKind = "shared_operation_id"
	// ProblemInvalidCaseParameter is a parameter a mock case names that the operation does not declare,
	// or a value of one that the server does not accept.
	ProblemInvalidCaseParameter ProblemKind = "invalid_case_parameter"
	// ProblemDuplicateCase is a mock case that names the same values as an earlier one of its operation.
	ProblemDuplicateCase ProblemKind = "duplicate_case"
	// ProblemInvalidCaseResponse is a response of a mock case that the server would not send.
	ProblemInvalidCaseResponse ProblemKind = "invalid_case_response"
)

// Problem is one reason the documents or the mock cases cannot be served.
type Problem struct {
	Kind ProblemKind
	// Document is the index of the document at fault, or -1 when the problem is in none.
	Document int
	// Pointer is the JSON Pointer of the fault within the document. It is empty when the fault is
	// the whole document or only Message says where it is.
	Pointer string
	Message string
}

func (p Problem) String() string {
	var place string
	if p.Document >= 0 {
		place = fmt.Sprintf("document %d", p.Document)
		if p.Pointer != "" {
			place += " at " + p.Pointer
		}
		place += ": "
	}
	return fmt.Sprintf("%s%s: %s", place, p.Kind, p.Message)
}

// ProblemsError lists every problem found at start-up.
type ProblemsError struct {
	Problems []Problem
}

func (e *ProblemsError) Error() string {
	var text strings.Builder
	fmt.Fprintf(&text, "openapi: %d problem(s)", len(e.Problems))
	for _, problem := range e.Problems {
		text.WriteString("\n- " + problem.String())
	}
	return text.String()
}

// operation is one method of one path, as its document declares it.
type operation struct {
	document int // index of the document
	raw      any // the document as decoded JSON, its numbers json.Number
	doc      *openapi3.T
	pointer  string // JSON Pointer of the operation within raw
	method   string
	template pathTemplate
	spec     *openapi3.Operation
	item     *openapi3.PathItem
	open     bool // served without credentials
}

// load returns the operations of the documents that can be read, and every problem of all documents.
// The operations may be served only when there is no problem. They are returned with the problems so
// that a later check can add its own. known holds the method and path of every declared operation, as
// operationKey writes them, and is nil when a document did not load, since what it declares is unknown.
func load(ctx context.Context, documents [][]byte) (operations []*operation, known map[string]bool, problems []Problem) {
	known = map[string]bool{}
	complete := true
	declared := map[string]*operation{}
	for index, data := range documents {
		found, reported := loadDocument(ctx, index, data)
		problems = append(problems, reported...)
		complete = complete && found != nil
		for _, op := range found {
			known[operationKey(op.method, op.template.path)] = true
			key := op.method + " " + op.template.shape
			first, duplicate := declared[key]
			if !duplicate {
				declared[key] = op
				operations = append(operations, op)
				continue
			}
			// Two such paths in one document make it invalid, which its validation reports.
			if first.document != index {
				problems = append(problems, Problem{
					Kind: ProblemDuplicateOperation, Document: index, Pointer: op.pointer,
					Message: fmt.Sprintf("%s %s is declared by document %d as %s",
						op.method, op.template.path, first.document, first.template.path),
				})
			}
		}
	}
	if !complete {
		known = nil
	}
	return operations, known, problems
}

// operationKey tells operations apart by method and by path as the document writes it.
func operationKey(method, path string) string { return method + " " + path }

// loadDocument returns nil operations only for a document that did not load. One that breaks the rules
// of OpenAPI counts as such, so that later code finds a value wherever the loaded model names one.
func loadDocument(ctx context.Context, index int, data []byte) ([]*operation, []Problem) {
	var problems []Problem
	report := func(kind ProblemKind, pointer, message string) {
		problems = append(problems, Problem{Kind: kind, Document: index, Pointer: pointer, Message: message})
	}

	raw, err := decodeJSON(data)
	if err != nil {
		report(ProblemInvalidDocument, "", "a document must be JSON: "+err.Error())
		return nil, problems
	}
	root, ok := raw.(map[string]any)
	if !ok {
		report(ProblemInvalidDocument, "", "a document must be a JSON object")
		return nil, problems
	}

	broken := inspect(raw, report)
	paths, _ := root["paths"].(map[string]any)
	for _, path := range []string{"/livez", "/readyz"} {
		if _, declared := paths[path]; declared {
			report(ProblemReservedPath, "/paths/"+escapePointer(path), path+" is reserved for health checks")
		}
	}

	version, _ := root["openapi"].(string)
	if (&openapi3.T{OpenAPI: version}).OpenAPIMajorMinor() != "3.1" {
		report(ProblemInvalidDocument, "/openapi", fmt.Sprintf("version %q is not a known 3.1 version", version))
		return nil, problems
	}
	if broken {
		return nil, problems
	}
	doc, err := openapi3.NewLoader().LoadFromData(data)
	if external := (*openapi3.DisallowedExternalRefError)(nil); errors.As(err, &external) {
		// The loader also follows a $ref in places inspect passes over, such as a callback
		// expression called "default".
		if !slices.ContainsFunc(problems, func(p Problem) bool { return p.Kind == ProblemExternalRef }) {
			report(ProblemExternalRef, "", externalRefMessage(external.Ref))
		}
		return nil, problems
	}
	if err != nil {
		report(ProblemInvalidDocument, "", err.Error())
		return nil, problems
	}
	invalid := validate(ctx, doc)
	for _, err := range invalid {
		var pointer string
		if undefined := (*openapi3.SecurityRequirementSchemeUndefinedError)(nil); errors.As(err, &undefined) {
			pointer = undefined.JSONPointer
		}
		report(ProblemInvalidDocument, pointer, err.Error())
	}
	if len(invalid) > 0 {
		return nil, problems // the model can hold a $ref that is part of a cycle, without a value
	}

	operations := []*operation{}
	items := doc.Paths.Map()
	for _, path := range slices.Sorted(maps.Keys(items)) {
		item := items[path]
		itemPointer := "/paths/" + escapePointer(path)
		template, err := parseTemplate(path)
		if err != nil {
			report(ProblemInvalidDocument, itemPointer, err.Error())
			continue
		}
		specs := item.Operations()
		for _, method := range slices.Sorted(maps.Keys(specs)) {
			pointer, ok := locateInItem(raw, itemPointer, strings.ToLower(method))
			if !ok {
				report(ProblemInvalidDocument, itemPointer, "$ref does not point directly at a path item")
				break
			}
			operations = append(operations, &operation{
				document: index, raw: raw, doc: doc, pointer: pointer,
				method: method, template: template, spec: specs[method], item: item,
				open: len(requirementsOf(doc, specs[method])) == 0,
			})
		}
	}
	return operations, problems
}

// validate returns every way doc breaks the rules of OpenAPI 3.1. Examples and defaults that do not
// match their schema break none, and whether a pattern is usable is for the schema's compiler to say.
func validate(ctx context.Context, doc *openapi3.T) []error {
	err := doc.Validate(ctx,
		openapi3.EnableMultiError(),
		openapi3.DisableExamplesValidation(),
		openapi3.DisableSchemaDefaultsValidation(),
		openapi3.DisableSchemaPatternValidation(),
		// The library takes the 3.1 field components.pathItems for an unknown one.
		openapi3.AllowExtraSiblingFields("pathItems"),
	)
	if err == nil {
		return nil
	}
	if all, ok := err.(openapi3.MultiError); ok {
		return all
	}
	return []error{err}
}

// decodeJSON decodes the one JSON value data holds, keeping its numbers as written.
func decodeJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("data after the top-level value")
	}
	return value, nil
}

// inspector walks a decoded document for what the loader drops silently or later code cannot serve. It
// tells a keyword from a name, such as a property called "$ref" or "default", and passes over literal
// values and extensions, except those a $ref points at.
type inspector struct {
	raw     any
	report  func(kind ProblemKind, pointer, message string)
	walked  map[string]bool // by pointer
	targets []string        // the pointers the $refs name
	broken  bool            // a null or a $ref to nothing was found, so the loaded model can hold nil
}

// inspect reports each $dynamicRef, each external $ref, each $ref that points at nothing and each null
// where OpenAPI takes none. A document with either of the last two is broken and must not be served.
func inspect(raw any, report func(kind ProblemKind, pointer, message string)) (broken bool) {
	i := &inspector{raw: raw, report: report, walked: map[string]bool{}}
	i.walk(raw, "")
	for n := 0; n < len(i.targets); n++ { // walking a target can add others
		i.walk(lookup(raw, i.targets[n]), i.targets[n])
	}
	return i.broken
}

func (i *inspector) walk(value any, pointer string) {
	if i.walked[pointer] {
		return
	}
	i.walked[pointer] = true
	switch value := value.(type) {
	case nil:
		i.broken = true
		i.report(ProblemInvalidDocument, pointer, "null is not allowed here")
	case []any:
		for n, element := range value {
			i.walk(element, pointer+"/"+strconv.Itoa(n))
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(value)) {
			child := pointer + "/" + escapePointer(key)
			switch key {
			case "$dynamicRef":
				i.report(ProblemDynamicRef, child, "$dynamicRef is not supported")
			case "$ref":
				i.ref(value[key], child)
			case "example", "value", "default", "const", "enum":
			case "properties", "patternProperties", "$defs", "dependentSchemas", "dependentRequired",
				"schemas", "parameters", "headers", "requestBodies", "responses", "securitySchemes",
				"examples", "links", "callbacks", "pathItems", "paths", "webhooks", "content", "encoding",
				"variables", "mapping", "scopes":
				if _, list := value[key].([]any); list && key == "examples" {
					continue // the literal values of a schema
				}
				names, ok := value[key].(map[string]any)
				if !ok {
					i.walk(value[key], child)
					continue
				}
				// Among these only the Paths and Responses Objects take extensions beside their names.
				extensible := key == "paths" || key == "responses" && child != "/components/responses"
				for _, name := range slices.Sorted(maps.Keys(names)) {
					if extensible && strings.HasPrefix(name, "x-") {
						continue
					}
					named := names[name]
					if link, ok := named.(map[string]any); ok && key == "links" {
						link = maps.Clone(link)
						delete(link, "parameters") // these two hold literal values in a link
						delete(link, "requestBody")
						named = link
					}
					i.walk(named, child+"/"+escapePointer(name))
				}
			default:
				if !strings.HasPrefix(key, "x-") {
					i.walk(value[key], child)
				}
			}
		}
	}
}

// ref judges the value of the $ref at pointer. The loader also resolves a pointer that leads through
// another $ref, where locate and the schema compiler find nothing.
func (i *inspector) ref(value any, pointer string) {
	ref, ok := value.(string)
	if !ok {
		i.walk(value, pointer) // the loader reports what is neither a string nor null
		return
	}
	if !strings.HasPrefix(ref, "#") {
		i.report(ProblemExternalRef, pointer, externalRefMessage(ref))
		return
	}
	target, err := url.PathUnescape(ref[1:])
	if err != nil || !strings.HasPrefix(target, "/") || lookup(i.raw, target) == nil {
		i.broken = true
		i.report(ProblemInvalidDocument, pointer, fmt.Sprintf("$ref %q does not point directly at a value", ref))
		return
	}
	i.targets = append(i.targets, target)
}

func externalRefMessage(ref string) string {
	return fmt.Sprintf("$ref %q leaves the document", ref)
}

// locate returns the JSON Pointer of the member key of the object at pointer, which is any but a Path Item
// Object. An object with a $ref is what that leads to: the loader ignores the members beside it, so one
// found there would name another schema than the one the loader read. The document must have loaded, since
// a cycle of references does not end.
func locate(raw any, pointer, key string) (string, bool) {
	return follow(raw, pointer, key, func(members map[string]any) bool { return members["$ref"] == nil })
}

// locateInItem is locate for the Path Item Object at pointer, whose own members the loader puts before
// those its $ref leads to, but for an empty list.
func locateInItem(raw any, pointer, key string) (string, bool) {
	return follow(raw, pointer, key, func(members map[string]any) bool {
		list, isList := members[key].([]any)
		return !isList || len(list) > 0
	})
}

// follow returns the pointer of the member key of the first object, from the one at pointer through each
// $ref, that has the member and whose own members count.
func follow(raw any, pointer, key string, own func(members map[string]any) bool) (string, bool) {
	for {
		members, _ := lookup(raw, pointer).(map[string]any)
		if members[key] != nil && own(members) {
			return pointer + "/" + escapePointer(key), true
		}
		ref, _ := members["$ref"].(string)
		target, err := url.PathUnescape(strings.TrimPrefix(ref, "#"))
		if err != nil || target == "" {
			return "", false
		}
		pointer = target
	}
}

// lookup returns the value at the JSON Pointer within raw, or nil.
func lookup(raw any, pointer string) any {
	for token := range strings.SplitSeq(strings.TrimPrefix(pointer, "/"), "/") {
		switch value := raw.(type) {
		case map[string]any:
			raw = value[strings.NewReplacer("~1", "/", "~0", "~").Replace(token)]
		case []any:
			i, err := strconv.Atoi(token)
			if err != nil || i < 0 || i >= len(value) {
				return nil
			}
			raw = value[i]
		default:
			return nil
		}
	}
	return raw
}

// escapePointer escapes one token of a JSON Pointer. A strings.Replacer takes several kilobytes for
// each token.
func escapePointer(token string) string {
	return strings.ReplaceAll(strings.ReplaceAll(token, "~", "~0"), "/", "~1")
}
