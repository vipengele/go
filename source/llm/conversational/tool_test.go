package conversational

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

type weatherIn struct {
	City string `json:"city"`
	Days int    `json:"days"`
}

func TestNewToolSchema(t *testing.T) {
	tool, err := NewTool("weather", "Forecast.", func(context.Context, weatherIn) (Result, error) {
		return Result{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	spec := tool.Spec()
	if spec.Name != "weather" || spec.Description != "Forecast." || spec.Uncached {
		t.Fatalf("Spec() = %+v", spec)
	}
	var schema struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(spec.Schema(), &schema); err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(spec.Schema(), &top); err != nil {
		t.Fatal(err)
	}
	if _, ok := top["$ref"]; ok {
		t.Fatalf("Schema() keeps a top-level $ref: %s", spec.Schema())
	}
	if schema.Type != "object" || schema.Properties["city"] == nil || schema.Properties["days"] == nil {
		t.Fatalf("Schema() = %s", spec.Schema())
	}
	type node struct {
		Next *node `json:"next"`
	}
	if _, err := NewTool("tree", "", func(context.Context, node) (Result, error) { return Result{}, nil }); err != nil {
		t.Fatalf("NewTool[recursive] = %v", err)
	}
	if !tool.Uncached().Spec().Uncached || tool.Spec().Uncached {
		t.Fatal("Uncached() must return a marked copy and leave the tool as it is")
	}
}

func TestToolSpecSchemaIsACopy(t *testing.T) {
	tool, err := NewTool("weather", "", noop)
	if err != nil {
		t.Fatal(err)
	}
	spec := tool.Spec()
	want := string(spec.Schema())
	spec.Schema()[0] = 'X'
	if got := string(spec.Schema()); got != want {
		t.Fatalf("Schema() = %s after a write to an earlier result, want %s", got, want)
	}
}

func TestNewToolRejects(t *testing.T) {
	ok := func(context.Context, empty) (Result, error) { return Result{}, nil }
	for _, name := range []string{"", "has space", "dot.ted", "é", strings.Repeat("a", 65)} {
		if _, err := NewTool(name, "", ok); err == nil {
			t.Errorf("NewTool(%q) accepted", name)
		}
	}
	for _, name := range []string{"a", "A-z_0", "Z", "9", "z", "a", "A", "0", strings.Repeat("a", 64)} {
		if _, err := NewTool(name, "", ok); err != nil {
			t.Errorf("NewTool(%q) = %v", name, err)
		}
	}
	if _, err := NewTool("n", "", func(context.Context, int) (Result, error) { return Result{}, nil }); err == nil {
		t.Error("NewTool[int] accepted a non-object input")
	}
	if _, err := NewTool("n", "", func(context.Context, chan int) (Result, error) { return Result{}, nil }); err == nil {
		t.Error("NewTool[chan int] accepted an input with no schema")
	}
	if _, err := NewTool[empty]("n", "", nil); err == nil {
		t.Error("NewTool accepted a nil handler")
	}
}

func TestToolRun(t *testing.T) {
	tool, err := NewTool("weather", "", func(_ context.Context, in weatherIn) (Result, error) {
		switch in.City {
		case "fail":
			return Result{}, errString("no forecast")
		case "reasoning":
			return Result{Content: []Content{Reasoning{Text: "x"}}}, nil
		}
		return Result{Content: []Content{Text{Text: in.City, Cache: true}, Image{MediaType: "image/png", Cache: true}}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		input   string
		want    string
		isError bool
	}{
		{"decodes", `{"city":"Lisbon","days":2}`, "Lisbon", false},
		{"empty input", ``, `missing field "city", missing field "days"`, true},
		{"missing field", `{"days":1}`, `invalid input: missing field "city"`, true},
		{"wrong type names the field", `{"city":"Lisbon","days":"secret-value"}`, `field "days"`, true},
		{"null", `null`, "expected an object", true},
		{"array", `[1]`, "expected an object", true},
		{"string", `"secret-value"`, "expected an object", true},
		{"not JSON", `{"city":"secret-value`, "not a valid JSON document", true},
		{"handler error", `{"city":"fail","days":1}`, "no forecast", true},
		{"other content", `{"city":"reasoning","days":1}`, "other than text and images", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			content, isError := tool.run(t.Context(), json.RawMessage(tc.input))
			if isError != tc.isError {
				t.Fatalf("isError = %v, want %v (%+v)", isError, tc.isError, content)
			}
			text := content[0].(Text).Text
			if !strings.Contains(text, tc.want) {
				t.Fatalf("text = %q, want it to contain %q", text, tc.want)
			}
			if strings.Contains(text, "secret-value") {
				t.Fatalf("text %q quotes the input", text)
			}
			for _, c := range content {
				if c.cached() {
					t.Fatalf("content %+v keeps its cacheable mark", c)
				}
			}
		})
	}
}

type requiredIn struct {
	Path string  `json:"path"`
	Note *string `json:"note,omitempty"`
	Ptr  string  `json:"ptr"`
}

func TestToolRequiredFields(t *testing.T) {
	calls := 0
	tool, err := NewTool("r", "", func(context.Context, requiredIn) (Result, error) {
		calls++
		return Result{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, input, want string
		called            bool
	}{
		{"absent", `{}`, `invalid input: missing field "path", missing field "ptr"`, false},
		{"optional absent", `{"path":"a","ptr":"b"}`, "", true},
		{"null counts as present", `{"path":null,"ptr":null}`, "", true},
		{"name is the schema's", `{"secret-value":1}`, `missing field "path"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls = 0
			content, isError := tool.run(t.Context(), json.RawMessage(tc.input))
			if (calls == 1) != tc.called || isError == tc.called {
				t.Fatalf("calls = %d, isError = %v, content %+v", calls, isError, content)
			}
			if !tc.called {
				text := content[0].(Text).Text
				if !strings.Contains(text, tc.want) || strings.Contains(text, "secret-value") {
					t.Fatalf("text = %q, want it to contain %q and not quote the input", text, tc.want)
				}
			}
		})
	}
}

func TestToolInputFields(t *testing.T) {
	type in struct {
		City string `json:"city"`
		Days int    `json:"days"`
	}
	calls := 0
	tool, err := NewTool("f", "", func(context.Context, in) (Result, error) {
		calls++
		return Result{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, input, want string
		called            bool
	}{
		{"missing reported before type error", `{"days":"tomorrow"}`, `invalid input: missing field "city"`, false},
		{"other spelling", `{"city":"Lisbon","CiTy":"Porto"}`, `invalid input: field "city" is given under another spelling`, false},
		{"given twice", `{"city":"a","city":"b","days":1}`, "", true},
		{"unknown field outside float64", `{"extra":1e400,"days":1}`, `invalid input: missing field "city"`, false},
		{"truncated object", `{`, "invalid input: not a valid JSON document", false},
		{"truncated value", `{"city":`, "invalid input: not a valid JSON document", false},
		{"nested values skipped", `{"extra":{"a":[1,{"b":"}"}]},"city":"x","days":1}`, "", true},
		{"malformed", `{"city":"x",`, "invalid input: not a valid JSON document", false},
		{"type error", `{"city":"x","days":"no"}`, `invalid input: field "days": expected int`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls = 0
			content, isError := tool.run(t.Context(), json.RawMessage(tc.input))
			if (calls == 1) != tc.called || isError == tc.called {
				t.Fatalf("calls = %d, isError = %v, content %+v", calls, isError, content)
			}
			if !tc.called {
				text := content[0].(Text).Text
				if text != tc.want || strings.Contains(text, "CiTy") || strings.Contains(text, "Porto") || strings.Contains(text, "tomorrow") {
					t.Fatalf("text = %q, want %q", text, tc.want)
				}
			}
		})
	}
}

func TestToolDuplicateKeyKeepsTheLastValue(t *testing.T) {
	var got string
	tool, err := NewTool("f", "", func(_ context.Context, in weatherIn) (Result, error) {
		got = in.City
		return Result{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if content, isError := tool.run(t.Context(), json.RawMessage(`{"city":"a","days":1,"city":"b"}`)); isError {
		t.Fatalf("run = %+v, an error result", content)
	}
	if got != "b" {
		t.Fatalf("handler got city %q, want the last value %q", got, "b")
	}
}

func TestToolDuplicateKeyDecodesOnlyTheLastValue(t *testing.T) {
	type in struct {
		City string `json:"city"`
		N    int    `json:"n"`
	}
	var got in
	tool, err := NewTool("f", "", func(_ context.Context, v in) (Result, error) {
		got = v
		return Result{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, input string
		want        in
	}{
		{"null last", `{"city":"Lisbon","city":null,"n":1}`, in{N: 1}},
		{"valid last after a type error", `{"city":"x","n":"x","n":1}`, in{City: "x", N: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got = in{}
			if content, isError := tool.run(t.Context(), json.RawMessage(tc.input)); isError {
				t.Fatalf("run = %+v, an error result", content)
			}
			if got != tc.want {
				t.Fatalf("handler got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestToolMapInputKeepsEveryKey(t *testing.T) {
	var got map[string]int
	tool, err := NewTool("f", "", func(_ context.Context, in map[string]int) (Result, error) {
		got = in
		return Result{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if content, isError := tool.run(t.Context(), json.RawMessage(`{"a":1,"b":2,"a":3}`)); isError {
		t.Fatalf("run = %+v, an error result", content)
	}
	if len(got) != 2 || got["a"] != 3 || got["b"] != 2 {
		t.Fatalf("handler got %v, want map[a:3 b:2]", got)
	}
}

func TestToolOtherSpellingAmongManyKeys(t *testing.T) {
	tool, err := NewTool("f", "", func(context.Context, weatherIn) (Result, error) {
		t.Error("handler called")
		return Result{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString(`{"days":1`)
	for i := range 1000 {
		b.WriteString(`,"extra` + strconv.Itoa(i) + `":` + strconv.Itoa(i))
	}
	b.WriteString(`,"CITY":"x"}`)
	content, isError := tool.run(t.Context(), json.RawMessage(b.String()))
	want := `invalid input: field "city" is given under another spelling`
	if text := content[0].(Text).Text; !isError || text != want {
		t.Fatalf("run = %q (isError %v), want %q", text, isError, want)
	}
}

func TestExecuteTruncatedInput(t *testing.T) {
	s := toolSet(t, handler(t, "ok", func(context.Context, sleepIn) (Result, error) {
		t.Error("handler called")
		return Result{}, nil
	}))
	msg := Message{Role: RoleAssistant, Content: []Content{callOf("1", "ok", `{`), callOf("2", "ok", `{"n":`)}}
	got, err := s.Execute(t.Context(), msg)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Content) != 2 {
		t.Fatalf("got %d results, want 2", len(got.Content))
	}
	for i, c := range got.Content {
		r, text := resultText(t, c)
		if want := strconv.Itoa(i + 1); r.ToolUseID != want {
			t.Errorf("result %d answers %q, want %q", i, r.ToolUseID, want)
		}
		if !r.IsError || text != "invalid input: not a valid JSON document" {
			t.Errorf("result %d = %+v, want the invalid JSON error", i, r)
		}
	}
}

type errString string

func (e errString) Error() string { return string(e) }
