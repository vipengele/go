package ai

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// codecVersion is the version of the JSON envelope [EncodeMessage] writes.
const codecVersion = 1

// UnsupportedVersionError is a decode of an envelope whose version this package does not read.
type UnsupportedVersionError struct {
	Version int
}

func (e *UnsupportedVersionError) Error() string {
	return fmt.Sprintf("ai: unsupported encoding version %d", e.Version)
}

// UnknownContentError is a decode of a content object whose type is not one of the Content types, or an
// encode of a Content that is not one of them.
type UnknownContentError struct {
	Type string
}

func (e *UnknownContentError) Error() string {
	return fmt.Sprintf("ai: unknown content type %q", e.Type)
}

type wireMessage struct {
	Role    Role              `json:"role"`
	Content []json.RawMessage `json:"content"`
}

type wireMessageEnvelope struct {
	V int `json:"v"`
	wireMessage
}

type wireText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// wireToolUse carries Input as a string of its exact text, so the document is not re-indented or
// re-escaped; a nil Input is null and an empty one is "". Like every string field, it is a JSON
// string, so invalid UTF-8 bytes in it become U+FFFD.
type wireToolUse struct {
	Type  string  `json:"type"`
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Input *string `json:"input"`
}

type wireToolResult struct {
	Type      string            `json:"type"`
	ToolUseID string            `json:"tool_use_id"`
	Content   []json.RawMessage `json:"content"`
	IsError   bool              `json:"is_error"`
}

type wireImage struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      []byte `json:"data"`
}

type wireReasoning struct {
	Type   string `json:"type"`
	Text   string `json:"text"`
	Opaque []byte `json:"opaque"`
}

// EncodeMessage encodes m as a JSON object in the envelope {"v":1,…}. Content is a tagged object whose
// type is text, tool_use, tool_result, image or reasoning. The Cache marks are not encoded. The output
// is not HTML-escaped. Strings are written as JSON strings, so invalid UTF-8 bytes in a string field
// are replaced with U+FFFD, as in any JSON request to a provider; byte slices (image data, reasoning
// opaque data) are base64 and exact. DecodeMessage returns a Message equal to m apart from the marks
// when m's strings are valid UTF-8. The error is an [*UnknownContentError].
func EncodeMessage(m Message) ([]byte, error) {
	w, err := toWireMessage(m)
	if err != nil {
		return nil, err
	}
	return marshal(wireMessageEnvelope{V: codecVersion, wireMessage: w}), nil
}

// DecodeMessage decodes the output of [EncodeMessage]. It returns an [*UnsupportedVersionError] for an
// unknown version and an [*UnknownContentError] for an unknown content type. Cache is false on every
// block, and the content is held by value.
func DecodeMessage(data []byte) (Message, error) {
	var probe struct {
		V int `json:"v"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return Message{}, fmt.Errorf("ai: decode message: %w", err)
	}
	if probe.V != codecVersion {
		return Message{}, &UnsupportedVersionError{Version: probe.V}
	}
	return DecodeMessageBody(data)
}

// EncodeMessageBody encodes m as [EncodeMessage] does, without the version: {"role":…,"content":[…]}. It
// is for embedding a Message in an envelope that carries its own version. An encoder that escapes HTML, as
// json.Marshal does, rewrites <, > and & in an embedded json.RawMessage, so a caller that keeps these bytes
// encodes its envelope with SetEscapeHTML(false).
func EncodeMessageBody(m Message) ([]byte, error) {
	w, err := toWireMessage(m)
	if err != nil {
		return nil, err
	}
	return marshal(w), nil
}

// DecodeMessageBody decodes the output of [EncodeMessageBody], with the content of [DecodeMessage] and its
// [*UnknownContentError]. It reads no version: the envelope that holds the body answers for that.
func DecodeMessageBody(data []byte) (Message, error) {
	var w wireMessage
	if err := json.Unmarshal(data, &w); err != nil {
		return Message{}, fmt.Errorf("ai: decode message: %w", err)
	}
	return fromWireMessage(w)
}

// marshal encodes v without escaping <, > and &, which would otherwise change the bytes of a stored
// document. The wire types hold only strings, numbers, booleans, byte slices and raw JSON that marshal
// produced, which always encode to a buffer, so the Encode error is discarded.
func marshal(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

func toWireMessage(m Message) (wireMessage, error) {
	c, err := toWireContent(m.Content)
	return wireMessage{Role: m.Role, Content: c}, err
}

func fromWireMessage(w wireMessage) (Message, error) {
	c, err := fromWireContent(w.Content)
	return Message{Role: w.Role, Content: c}, err
}

func toWireContent(cs []Content) ([]json.RawMessage, error) {
	if cs == nil {
		return nil, nil
	}
	out := make([]json.RawMessage, len(cs))
	for i, c := range cs {
		var w any
		switch c := c.(type) {
		case Text:
			w = wireText{Type: "text", Text: c.Text}
		case ToolUse:
			var in *string
			if c.Input != nil {
				s := string(c.Input)
				in = &s
			}
			w = wireToolUse{Type: "tool_use", ID: c.ID, Name: c.Name, Input: in}
		case ToolResult:
			nested, err := toWireContent(c.Content)
			if err != nil {
				return nil, err
			}
			w = wireToolResult{Type: "tool_result", ToolUseID: c.ToolUseID, Content: nested, IsError: c.IsError}
		case Image:
			w = wireImage{Type: "image", MediaType: c.MediaType, Data: c.Data}
		case Reasoning:
			w = wireReasoning{Type: "reasoning", Text: c.Text, Opaque: c.Opaque}
		default:
			return nil, &UnknownContentError{Type: fmt.Sprintf("%T", c)}
		}
		out[i] = marshal(w)
	}
	return out, nil
}

func fromWireContent(raws []json.RawMessage) ([]Content, error) {
	if raws == nil {
		return nil, nil
	}
	out := make([]Content, len(raws))
	for i, raw := range raws {
		c, err := decodeContent(raw)
		if err != nil {
			return nil, err
		}
		out[i] = c
	}
	return out, nil
}

func decodeContent(raw json.RawMessage) (Content, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, fmt.Errorf("ai: decode content: %w", err)
	}
	switch head.Type {
	case "text":
		var w wireText
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, fmt.Errorf("ai: decode text: %w", err)
		}
		return Text{Text: w.Text}, nil
	case "tool_use":
		var w wireToolUse
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, fmt.Errorf("ai: decode tool_use: %w", err)
		}
		t := ToolUse{ID: w.ID, Name: w.Name}
		if w.Input != nil {
			t.Input = json.RawMessage(*w.Input)
		}
		return t, nil
	case "tool_result":
		var w wireToolResult
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, fmt.Errorf("ai: decode tool_result: %w", err)
		}
		nested, err := fromWireContent(w.Content)
		if err != nil {
			return nil, err
		}
		return ToolResult{ToolUseID: w.ToolUseID, Content: nested, IsError: w.IsError}, nil
	case "image":
		var w wireImage
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, fmt.Errorf("ai: decode image: %w", err)
		}
		return Image{MediaType: w.MediaType, Data: w.Data}, nil
	case "reasoning":
		var w wireReasoning
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, fmt.Errorf("ai: decode reasoning: %w", err)
		}
		return Reasoning{Text: w.Text, Opaque: w.Opaque}, nil
	}
	return nil, &UnknownContentError{Type: head.Type}
}
