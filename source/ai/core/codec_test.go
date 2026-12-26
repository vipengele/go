package ai

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func awkwardMessage() Message {
	return Message{Role: RoleAssistant, Content: []Content{
		Text{Text: "a < b & c > d \u2028 \"q\""},
		Text{},
		ToolUse{ID: "t1", Name: "run", Input: json.RawMessage("{ \"a\" :\n\t\"<x>&\\u0041\\n\" }")},
		ToolUse{ID: "t2", Name: "nil"},
		ToolUse{ID: "t3", Name: "empty", Input: json.RawMessage{}},
		ToolResult{ToolUseID: "t1", IsError: true, Content: []Content{
			Text{Text: "out"},
			Image{MediaType: "image/png", Data: []byte{0, 1, 0xff}},
		}},
		ToolResult{ToolUseID: "t2"},
		Image{MediaType: "image/png"},
		Image{MediaType: "image/png", Data: []byte{}},
		Reasoning{Text: "think", Opaque: []byte{0xff, 0xfe, 0x00, '<', '&'}},
		Reasoning{},
	}}
}

func clearMarks(m Message) Message {
	out := Message{Role: m.Role}
	if m.Content == nil {
		return out
	}
	out.Content = make([]Content, len(m.Content))
	for i, c := range m.Content {
		switch c := c.(type) {
		case Text:
			c.Cache = false
			out.Content[i] = c
		case ToolUse:
			c.Cache = false
			out.Content[i] = c
		case ToolResult:
			c.Cache = false
			out.Content[i] = c
		case Image:
			c.Cache = false
			out.Content[i] = c
		default:
			out.Content[i] = c
		}
	}
	return out
}

func TestMessageRoundTrip(t *testing.T) {
	m := awkwardMessage()
	data, err := EncodeMessage(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), `{"v":1,`) {
		t.Errorf("no envelope: %s", data)
	}
	for _, bad := range []string{`\u003c`, `\u0026`, `\u003e`} {
		if strings.Contains(string(data), bad) {
			t.Errorf("HTML-escaped %s in %s", bad, data)
		}
	}
	got, err := DecodeMessage(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, m) {
		t.Errorf("round trip\n got %#v\nwant %#v", got, m)
	}
}

func TestMarksAreNotEncoded(t *testing.T) {
	m := Message{Role: RoleUser, Content: []Content{
		Text{Text: "a", Cache: true},
		ToolUse{ID: "i", Name: "n", Input: json.RawMessage(`{}`), Cache: true},
		ToolResult{ToolUseID: "i", Cache: true},
		Image{MediaType: "image/png", Cache: true},
	}}
	data, err := EncodeMessage(m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeMessage(data)
	if err != nil {
		t.Fatal(err)
	}
	want := clearMarks(m)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
	// Decoding drops unknown fields, so only the bytes show a mark the encoder writes.
	unmarked, err := EncodeMessage(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(unmarked) {
		t.Errorf("marks change the encoding\n got %s\nwant %s", data, unmarked)
	}
}

func TestMessageNilContentRoundTrip(t *testing.T) {
	for _, m := range []Message{{Role: RoleUser}, {Role: RoleUser, Content: []Content{}}} {
		data, err := EncodeMessage(m)
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodeMessage(data)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, m) {
			t.Errorf("got %#v, want %#v", got, m)
		}
	}
}

func TestInvalidUTF8IsReplaced(t *testing.T) {
	data, err := EncodeMessage(Message{Role: RoleUser, Content: []Content{Text{Text: "a\xffb"}}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeMessage(data)
	if err != nil {
		t.Fatal(err)
	}
	want := Message{Role: RoleUser, Content: []Content{Text{Text: "a\ufffdb"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
}

func TestDecodeUnknownVersion(t *testing.T) {
	for in, version := range map[string]int{
		`{"v":2,"role":"user","content":[]}`:            2,
		`{"v":2,"role":"user","content":{"blocks":[]}}`: 2,
		`{"v":2,"role":{"name":"user"},"content":[]}`:   2,
		`{"role":"user","content":[]}`:                  0,
	} {
		var verr *UnsupportedVersionError
		if _, err := DecodeMessage([]byte(in)); !errors.As(err, &verr) || verr.Version != version {
			t.Errorf("DecodeMessage(%s) = %v, want UnsupportedVersionError %d", in, err, version)
		}
	}
}

func TestDecodeUnknownContentType(t *testing.T) {
	var cerr *UnknownContentError
	_, err := DecodeMessage([]byte(`{"v":1,"role":"user","content":[{"type":"video"}]}`))
	if !errors.As(err, &cerr) || cerr.Type != "video" {
		t.Errorf("err = %v, want UnknownContentError video", err)
	}
}

func TestEncodeRejectsPointerContent(t *testing.T) {
	var cerr *UnknownContentError
	_, err := EncodeMessage(Message{Content: []Content{&Text{}}})
	if !errors.As(err, &cerr) {
		t.Errorf("err = %v, want UnknownContentError", err)
	}
}

func TestDecodeMalformed(t *testing.T) {
	msg := func(content string) string { return `{"v":1,"role":"user","content":[` + content + `]}` }
	for name, in := range map[string]string{
		"not json":            `{`,
		"content not object":  msg(`1`),
		"text":                msg(`{"type":"text","text":1}`),
		"tool_use":            msg(`{"type":"tool_use","id":1}`),
		"tool_result":         msg(`{"type":"tool_result","content":1}`),
		"image":               msg(`{"type":"image","data":"***"}`),
		"reasoning":           msg(`{"type":"reasoning","opaque":"***"}`),
		"nested unknown type": msg(`{"type":"tool_result","content":[{"type":"video"}]}`),
	} {
		if _, err := DecodeMessage([]byte(in)); err == nil {
			t.Errorf("DecodeMessage(%s) succeeded", name)
		}
	}
	var cerr *UnknownContentError
	_, err := DecodeMessage([]byte(msg(`{"type":"tool_result","content":[{"type":"video"}]}`)))
	if !errors.As(err, &cerr) || cerr.Type != "video" {
		t.Errorf("nested err = %v, want UnknownContentError video", err)
	}
}

func TestEncodeRejectsNestedForeignContent(t *testing.T) {
	var cerr *UnknownContentError
	nested := Message{Content: []Content{ToolResult{Content: []Content{&Text{}}}}}
	if _, err := EncodeMessage(nested); !errors.As(err, &cerr) || cerr.Type != "*ai.Text" {
		t.Errorf("nested err = %v, want UnknownContentError *ai.Text", err)
	}
}

func TestCodecErrorMessages(t *testing.T) {
	if got, want := (&UnsupportedVersionError{Version: 3}).Error(), "ai: unsupported encoding version 3"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := (&UnknownContentError{Type: "video"}).Error(), `ai: unknown content type "video"`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func storedMessage() (Message, string) {
	m := Message{Role: RoleAssistant, Content: []Content{
		Text{Text: "a < b & c > d \u2028 \"q\""},
		ToolUse{ID: "t1", Name: "run", Input: json.RawMessage("{ \"a\" :\n\t\"<x>&\\u0041\\n\" }")},
		ToolUse{ID: "t2", Name: "nil"},
		ToolResult{ToolUseID: "t1", IsError: true, Content: []Content{
			Image{MediaType: "image/png", Data: []byte{0, 1, 0xff}},
		}},
		ToolResult{ToolUseID: "t2"},
		Reasoning{Text: "think", Opaque: []byte{0xff, '<'}},
	}}
	body := `"role":"assistant","content":[` +
		`{"type":"text","text":"a < b & c > d \u2028 \"q\""},` +
		`{"type":"tool_use","id":"t1","name":"run","input":"{ \"a\" :\n\t\"<x>&\\u0041\\n\" }"},` +
		`{"type":"tool_use","id":"t2","name":"nil","input":null},` +
		`{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","media_type":"image/png","data":"AAH/"}],"is_error":true},` +
		`{"type":"tool_result","tool_use_id":"t2","content":null,"is_error":false},` +
		`{"type":"reasoning","text":"think","opaque":"/zw="}]}`
	return m, body
}

func TestEncodedBytes(t *testing.T) {
	m, body := storedMessage()
	for name, tc := range map[string]struct {
		encode func(Message) ([]byte, error)
		want   string
	}{
		"versioned": {EncodeMessage, `{"v":1,` + body},
		"body":      {EncodeMessageBody, `{` + body},
	} {
		got, err := tc.encode(m)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("%s\n got %s\nwant %s", name, got, tc.want)
		}
	}
}

func TestMessageBodyRoundTrip(t *testing.T) {
	m := awkwardMessage()
	data, err := EncodeMessageBody(m)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["v"]; ok {
		t.Errorf("body carries a version: %s", data)
	}
	got, err := DecodeMessageBody(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, m) {
		t.Errorf("round trip\n got %#v\nwant %#v", got, m)
	}
}

func TestMessageBodyErrors(t *testing.T) {
	var cerr *UnknownContentError
	if _, err := EncodeMessageBody(Message{Content: []Content{&Text{}}}); !errors.As(err, &cerr) {
		t.Errorf("EncodeMessageBody err = %v, want UnknownContentError", err)
	}
	if _, err := DecodeMessageBody([]byte(`{"role":"user","content":[{"type":"video"}]}`)); !errors.As(err, &cerr) || cerr.Type != "video" {
		t.Errorf("DecodeMessageBody err = %v, want UnknownContentError video", err)
	}
	if _, err := DecodeMessageBody([]byte(`{`)); err == nil {
		t.Error("DecodeMessageBody of malformed JSON succeeded")
	}
}
