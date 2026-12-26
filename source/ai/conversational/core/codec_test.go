package conversational

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"go.vipengele.org/ai/core"
)

func awkwardMessage() ai.Message {
	return ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{
		ai.Text{Text: "a < b & c > d \u2028 \"q\""},
		ai.Text{},
		ai.ToolUse{ID: "t1", Name: "run", Input: json.RawMessage("{ \"a\" :\n\t\"<x>&\\u0041\\n\" }")},
		ai.ToolUse{ID: "t2", Name: "nil"},
		ai.ToolUse{ID: "t3", Name: "empty", Input: json.RawMessage{}},
		ai.ToolResult{ToolUseID: "t1", IsError: true, Content: []ai.Content{
			ai.Text{Text: "out"},
			ai.Image{MediaType: "image/png", Data: []byte{0, 1, 0xff}},
		}},
		ai.ToolResult{ToolUseID: "t2"},
		ai.Image{MediaType: "image/png"},
		ai.Image{MediaType: "image/png", Data: []byte{}},
		ai.Reasoning{Text: "think", Opaque: []byte{0xff, 0xfe, 0x00, '<', '&'}},
		ai.Reasoning{},
	}}
}

func TestResponseRoundTrip(t *testing.T) {
	for _, stop := range []StopReason{StopToolUse, "from_the_future"} {
		r := Response{
			Message: awkwardMessage(),
			Stop:    stop,
			Usage:   ai.Usage{Input: 1, Output: 2, CacheRead: 3, CacheWrite: 4},
		}
		data, err := EncodeResponse(r)
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodeResponse(data)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, r) {
			t.Errorf("round trip\n got %#v\nwant %#v", got, r)
		}
	}
}

// A record stores an encoded Response as it is, so its bytes are part of the stored form.
func TestEncodedResponseBytes(t *testing.T) {
	r := Response{
		Message: ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{
			ai.Text{Text: "a < b & c > d \u2028 \"q\""},
			ai.ToolUse{ID: "t1", Name: "run", Input: json.RawMessage("{ \"a\" :\n\t\"<x>&\\u0041\\n\" }")},
			ai.ToolResult{ToolUseID: "t1", Content: []ai.Content{ai.Image{MediaType: "image/png", Data: []byte{0, 1, 0xff}}}},
			ai.Reasoning{Text: "think", Opaque: []byte{0xff, '<'}},
		}},
		Stop:  StopToolUse,
		Usage: ai.Usage{Input: 1, Output: 2, CacheRead: 3, CacheWrite: 4},
	}
	want := `{"v":1,"message":{"role":"assistant","content":[` +
		`{"type":"text","text":"a < b & c > d \u2028 \"q\""},` +
		`{"type":"tool_use","id":"t1","name":"run","input":"{ \"a\" :\n\t\"<x>&\\u0041\\n\" }"},` +
		`{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","media_type":"image/png","data":"AAH/"}],"is_error":false},` +
		`{"type":"reasoning","text":"think","opaque":"/zw="}]},` +
		`"stop":"tool_use","usage":{"input":1,"output":2,"cache_read":3,"cache_write":4}}`
	got, err := EncodeResponse(r)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}

func TestDecodeResponseWithoutMessage(t *testing.T) {
	for _, in := range []string{`{"v":1}`, `{"v":1,"message":null}`} {
		got, err := DecodeResponse([]byte(in))
		if err != nil || !reflect.DeepEqual(got, Response{}) {
			t.Errorf("DecodeResponse(%s) = %#v, %v; want the zero Response", in, got, err)
		}
	}
}

func TestDecodeResponseUnknownVersion(t *testing.T) {
	for in, version := range map[string]int{
		`{"v":9}`: 9,
		`{"v":2,"message":{"content":[{"type":"video"}]}}`: 2,
	} {
		var verr *ai.UnsupportedVersionError
		if _, err := DecodeResponse([]byte(in)); !errors.As(err, &verr) || verr.Version != version {
			t.Errorf("DecodeResponse(%s) = %v, want UnsupportedVersionError %d", in, err, version)
		}
	}
}

func TestDecodeResponseMalformed(t *testing.T) {
	msg := func(content string) string { return `{"v":1,"message":{"role":"user","content":[` + content + `]}}` }
	for name, in := range map[string]string{
		"not json":            `{`,
		"message not object":  `{"v":1,"message":1}`,
		"content not object":  msg(`1`),
		"text":                msg(`{"type":"text","text":1}`),
		"tool_use":            msg(`{"type":"tool_use","id":1}`),
		"tool_result":         msg(`{"type":"tool_result","content":1}`),
		"image":               msg(`{"type":"image","data":"***"}`),
		"reasoning":           msg(`{"type":"reasoning","opaque":"***"}`),
		"nested unknown type": msg(`{"type":"tool_result","content":[{"type":"video"}]}`),
	} {
		if _, err := DecodeResponse([]byte(in)); err == nil {
			t.Errorf("DecodeResponse(%s) succeeded", name)
		}
	}
}

func TestEncodeResponseRejectsForeignContent(t *testing.T) {
	var cerr *ai.UnknownContentError
	if _, err := EncodeResponse(Response{Message: ai.Message{Content: []ai.Content{&ai.Text{}}}}); !errors.As(err, &cerr) {
		t.Errorf("EncodeResponse err = %v, want UnknownContentError", err)
	}
}
