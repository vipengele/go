package conversational

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/ai/core"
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
			return Result{Content: []ai.Content{ai.Reasoning{Text: "x"}}}, nil
		}
		return Result{Content: []ai.Content{ai.Text{Text: in.City, Cache: true}, ai.Image{MediaType: "image/png", Cache: true}}}, nil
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
		{"empty input", ``, "", false},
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
			text := content[0].(ai.Text).Text
			if !strings.Contains(text, tc.want) {
				t.Fatalf("text = %q, want it to contain %q", text, tc.want)
			}
			if strings.Contains(text, "secret-value") {
				t.Fatalf("text %q quotes the input", text)
			}
			for _, c := range content {
				if ai.IsCacheable(c) {
					t.Fatalf("content %+v keeps its cacheable mark", c)
				}
			}
		})
	}
}

// version decodes itself from JSON, ticket from text; each refuses a value starting with "secret-value"
// with an error that quotes it.
type version string

func (v *version) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, (*string)(v)); err != nil {
		return fmt.Errorf("version: %w", err)
	}
	return refuse(string(*v))
}

type ticket string

func (t *ticket) UnmarshalText(b []byte) error {
	*t = ticket(b)
	return refuse(string(b))
}

// spanFrom is a span that decodes itself by the method of encoding/json/v2 alone.
type spanFrom struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (s *spanFrom) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	b, err := d.ReadValue()
	if err != nil {
		return err
	}
	return (*span)(s).UnmarshalJSON(b)
}

func refuse(s string) error {
	if strings.HasPrefix(s, "secret-value") {
		return errString("refused " + s)
	}
	return nil
}

// span decodes itself as a whole: it needs both of its members, so neither decodes alone.
type span struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (s *span) UnmarshalJSON(b []byte) error {
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	if m["from"] == "" || m["to"] == "" {
		return errString("a member is missing")
	}
	s.From, s.To = m["from"], m["to"]
	return refuse(s.To)
}

type bookingIn struct {
	When    time.Time `json:"when"`
	Version version   `json:"version"`
	Ticket  ticket    `json:"ticket"`
	Leg     struct {
		At time.Time `json:"at"`
		N  int       `json:"n"`
	} `json:"leg"`
	Stops []time.Time `json:"stops"`
	Span  span        `json:"span"`
	Plain plain       `json:"plain"`
	Days  int         `json:"days"`
}

// plain returns the error of its decoder as it is; wrapping decodes itself and wraps the error.
type plain string

func (p *plain) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, (*string)(p)) }

type wrapping struct {
	Days int  `json:"days"`
	Span span `json:"span"`
}

func (w *wrapping) UnmarshalJSON(b []byte) error {
	type alias wrapping
	if err := json.Unmarshal(b, (*alias)(w)); err != nil {
		return fmt.Errorf("wrapping: %w", err)
	}
	return nil
}

func TestToolRunNamesTheFieldOfARefusedValue(t *testing.T) {
	const (
		anyValue = "invalid input: a value has the wrong format"
		notJSON  = "invalid input: not a valid JSON document"
	)
	field := func(name string) string {
		return `invalid input: field "` + name + `": the value has the wrong format`
	}
	typed := func(name, typ string) string { return `invalid input: field "` + name + `": expected ` + typ }
	from := handler(t, "t", func(context.Context, spanFrom) (Result, error) { return Result{}, nil })
	wraps := handler(t, "t", func(context.Context, wrapping) (Result, error) { return Result{}, nil })
	booking := handler(t, "t", func(context.Context, bookingIn) (Result, error) { return Result{}, nil })
	itself := handler(t, "t", func(context.Context, span) (Result, error) { return Result{}, nil })
	pointer := handler(t, "t", func(context.Context, *span) (Result, error) { return Result{}, nil })
	const ok = `"2026-01-02T03:04:05Z"`
	tests := []struct {
		name  string
		tool  Tool
		input string
		want  string
	}{
		{"time.Time", booking, `{"ticket":"a","when":"secret-value"}`, field("when")},
		{"UnmarshalJSON", booking, `{"when":` + ok + `,"version":"secret-value"}`, field("version")},
		{"UnmarshalJSON wrapping a type error", booking, `{"version":["secret-value"]}`, field("version")},
		{"UnmarshalJSON returning a type error", booking, `{"span":{"from":1,"to":"b"}}`, field("span")},
		{"UnmarshalJSON returning a type error of the value", booking, `{"plain":["secret-value"]}`, field("plain")},
		{"type error named like a sound member", booking, `{"span":{"days":1},"days":1}`, field("span")},
		{"type error beside a refused value", booking, `{"days":"secret-value","when":"secret-value"}`, typed("days", "int")},
		{"type error after a refused value", booking, `{"when":"secret-value","days":"secret-value"}`, typed("days", "int")},
		{"type error of another field at the same path", booking, `{"span":{"days":1},"days":"secret-value"}`, typed("days", "int")},
		{"nested type error", booking, `{"leg":{"n":"secret-value"}}`, typed("leg.n", "int")},
		{"repeated member of the wrong type", booking, `{"days":"secret-value","days":1}`, anyValue},
		{"repeated member with a type error inside", booking, `{"span":{"from":1},"span":{"from":"a","to":"b"}}`, anyValue},
		{"input that decodes itself and wraps a type error", wraps, `{"days":"secret-value"}`, anyValue},
		{"input that decodes itself with a type error inside", wraps, `{"span":{"from":1,"to":"b"}}`, anyValue},
		{"input that decodes itself by UnmarshalJSONFrom", from, `{"from":"a","to":"secret-value"}`, anyValue},
		{"UnmarshalText", booking, `{"when":` + ok + `,"ticket":"secret-value"}`, field("ticket")},
		{"two refused values", booking, `{"when":"secret-value","ticket":"secret-value"}`, field("ticket")},
		{"nested object", booking, `{"when":` + ok + `,"leg":{"at":"secret-value"}}`, field("leg")},
		{"slice", booking, `{"when":` + ok + `,"stops":[` + ok + `,"secret-value"]}`, field("stops")},
		{"field that needs all its members", booking, `{"span":{"from":"a","to":"secret-value"}}`, field("span")},
		{"repeated member", booking, `{"when":"secret-value","when":` + ok + `}`, anyValue},
		{"input that decodes itself", itself, `{"from":"a","to":"secret-value"}`, anyValue},
		{"pointer to an input that decodes itself", pointer, `{"from":"a","to":"secret-value"}`, anyValue},
		{"truncated", booking, `{"when":"secret-value"`, notJSON},
		{"trailing data", booking, `{"when":"secret-value"} secret-value`, notJSON},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Repeated, since a field picked in map order would differ between runs.
			for range 20 {
				content, isError := tc.tool.run(t.Context(), json.RawMessage(tc.input))
				if text := content[0].(ai.Text).Text; !isError || text != tc.want {
					t.Fatalf("run() = %q, %v, want the error %q", text, isError, tc.want)
				}
			}
		})
	}
}

func TestExecuteTruncatedInput(t *testing.T) {
	s := toolSet(t, handler(t, "ok", func(context.Context, sleepIn) (Result, error) {
		t.Error("handler called")
		return Result{}, nil
	}))
	msg := ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{callOf("1", "ok", `{`), callOf("2", "ok", `{"n":`)}}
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
