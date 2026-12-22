package anthropic

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/packages/param"
	"go.vipengele.org/ai/conversational/core"
)

// params maps req and the model's settings to the SDK's message parameters, with the cache breakpoints of
// placeBreakpoints. Input it cannot map is a conversational.Error of kind InvalidRequest whose cause names
// the position at fault and never the content.
//
// A Text with no text, or only whitespace, is dropped from the system prompt, the messages and the tool results: the provider
// rejects an empty or whitespace-only text block, and a streamed block that received no delta folds into one. Positions in
// breakpoints and in error causes are those of the request, dropped blocks included. A message left with no
// content is refused.
//
// In a user message every tool result comes before any other block sent, as the provider requires; a tool
// result that follows one is refused rather than moved, since breakpoints are positions in the request.
func (s settings) params(req conversational.Request) (sdk.MessageNewParams, error) {
	p := sdk.MessageNewParams{
		Model:     sdk.Model(s.model),
		MaxTokens: int64(s.maxTokens),
	}
	if s.temperature != nil {
		p.Temperature = sdk.Float(*s.temperature)
	}
	switch s.thinking {
	case thinkingUnset:
	case thinkingOff:
		p.Thinking = sdk.ThinkingConfigParamUnion{OfDisabled: &sdk.ThinkingConfigDisabledParam{}}
	case thinkingBudget:
		p.Thinking = sdk.ThinkingConfigParamOfEnabled(int64(s.budget))
	case thinkingAdaptive:
		p.Thinking = sdk.ThinkingConfigParamUnion{OfAdaptive: &sdk.ThinkingConfigAdaptiveParam{}}
	}
	bp := placeBreakpoints(req)
	cc := s.cacheControl()

	for i, t := range req.System {
		if blank(t.Text) {
			continue
		}
		p.System = append(p.System, sdk.TextBlockParam{Text: t.Text, CacheControl: at(i, bp.system, cc)})
	}
	for i, spec := range req.Tools.Specs() {
		tool, err := toolParam(spec)
		if err != nil {
			return sdk.MessageNewParams{}, invalid("tool %d: %v", i, err)
		}
		tool.CacheControl = at(i, bp.tool, cc)
		p.Tools = append(p.Tools, sdk.ToolUnionParam{OfTool: &tool})
	}
	for i, m := range req.Messages {
		var role sdk.MessageParamRole
		switch m.Role {
		case conversational.RoleUser:
			role = sdk.MessageParamRoleUser
		case conversational.RoleAssistant:
			role = sdk.MessageParamRoleAssistant
		default:
			return sdk.MessageNewParams{}, invalid("message %d: unknown role", i)
		}
		blocks := make([]sdk.ContentBlockParamUnion, 0, len(m.Content))
		other := false
		for j, c := range m.Content {
			if t, ok := c.(conversational.Text); ok && blank(t.Text) {
				continue
			}
			if _, ok := c.(conversational.ToolResult); !ok {
				other = true
			} else if other && role == sdk.MessageParamRoleUser {
				return sdk.MessageNewParams{}, invalid("message %d content %d: a tool result follows other content", i, j)
			}
			want := -1
			if i == bp.message {
				want = bp.block
			}
			b, err := contentBlock(c, at(j, want, cc))
			if err != nil {
				return sdk.MessageNewParams{}, invalid("message %d content %d: %v", i, j, err)
			}
			blocks = append(blocks, b)
		}
		if len(blocks) == 0 {
			return sdk.MessageNewParams{}, invalid("message %d: no content", i)
		}
		p.Messages = append(p.Messages, sdk.MessageParam{Role: role, Content: blocks})
	}
	return p, nil
}

// blank reports whether s is empty or only whitespace, which the provider rejects as a text block.
func blank(s string) bool { return strings.TrimSpace(s) == "" }

// toolParam maps a tool's spec. The input schema goes to the provider as the document ToolSpec.Schema
// returns, unchanged: the tools open the prefix the provider caches, so their bytes are the same on every
// request.
func toolParam(spec conversational.ToolSpec) (sdk.ToolParam, error) {
	raw := spec.Schema()
	var doc struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Type != "object" {
		return sdk.ToolParam{}, errors.New(`the input schema is not a JSON object of "type" "object"`)
	}
	schema := param.Override[sdk.ToolInputSchemaParam](json.RawMessage(raw))
	tool := sdk.ToolParam{Name: spec.Name, InputSchema: schema}
	if spec.Description != "" {
		tool.Description = sdk.String(spec.Description)
	}
	return tool, nil
}

// contentBlock maps one block of a message, carrying cc, which is a breakpoint or the zero value.
//
// A Reasoning becomes a thinking block whose signature is its Opaque, unchanged: the provider rejects a
// request whose earlier thinking block differs from the one it returned, so the signature is never
// re-encoded, trimmed or normalised, and one that a JSON string cannot carry byte for byte is refused.
// A thinking block carries no breakpoint.
//
// A Reasoning whose Opaque starts with redactedPrefix stands for a redacted_thinking block: the rest of the
// Opaque is its data, sent back unchanged. No signature starts with the prefix, whose colon is outside the
// base64 alphabet.
func contentBlock(c conversational.Content, cc sdk.CacheControlEphemeralParam) (sdk.ContentBlockParamUnion, error) {
	switch v := c.(type) {
	case conversational.Text:
		return sdk.ContentBlockParamUnion{OfText: &sdk.TextBlockParam{Text: v.Text, CacheControl: cc}}, nil
	case conversational.ToolUse:
		input := v.Input
		if len(input) == 0 {
			input = json.RawMessage(`{}`)
		}
		return sdk.ContentBlockParamUnion{OfToolUse: &sdk.ToolUseBlockParam{
			ID: v.ID, Name: v.Name, Input: input, CacheControl: cc,
		}}, nil
	case conversational.ToolResult:
		res := sdk.ToolResultBlockParam{ToolUseID: v.ToolUseID, CacheControl: cc}
		if v.IsError {
			res.IsError = sdk.Bool(true)
		}
		for k, n := range v.Content {
			switch n := n.(type) {
			case conversational.Text:
				if blank(n.Text) {
					continue
				}
				res.Content = append(res.Content, sdk.ToolResultBlockParamContentUnion{OfText: &sdk.TextBlockParam{Text: n.Text}})
			case conversational.Image:
				img, err := imageBlock(n, sdk.CacheControlEphemeralParam{})
				if err != nil {
					return sdk.ContentBlockParamUnion{}, fmt.Errorf("tool result content %d: %w", k, err)
				}
				res.Content = append(res.Content, sdk.ToolResultBlockParamContentUnion{OfImage: &img})
			default:
				return sdk.ContentBlockParamUnion{}, fmt.Errorf("tool result content %d: neither text nor an image", k)
			}
		}
		return sdk.ContentBlockParamUnion{OfToolResult: &res}, nil
	case conversational.Image:
		img, err := imageBlock(v, cc)
		if err != nil {
			return sdk.ContentBlockParamUnion{}, err
		}
		return sdk.ContentBlockParamUnion{OfImage: &img}, nil
	case conversational.Reasoning:
		if len(v.Opaque) == 0 {
			return sdk.ContentBlockParamUnion{}, errors.New("reasoning has no signature")
		}
		if !utf8.Valid(v.Opaque) {
			return sdk.ContentBlockParamUnion{}, errors.New("reasoning has a signature that is not UTF-8")
		}
		if data, ok := strings.CutPrefix(string(v.Opaque), redactedPrefix); ok {
			return sdk.ContentBlockParamUnion{OfRedactedThinking: &sdk.RedactedThinkingBlockParam{Data: data}}, nil
		}
		return sdk.ContentBlockParamUnion{OfThinking: &sdk.ThinkingBlockParam{
			Thinking: v.Text, Signature: string(v.Opaque),
		}}, nil
	}
	return sdk.ContentBlockParamUnion{}, errors.New("unknown content type")
}

// imageBlock maps an image to a base64 source. The media type is one the provider accepts.
func imageBlock(img conversational.Image, cc sdk.CacheControlEphemeralParam) (sdk.ImageBlockParam, error) {
	mt := sdk.Base64ImageSourceMediaType(img.MediaType)
	switch mt {
	case sdk.Base64ImageSourceMediaTypeImageJPEG, sdk.Base64ImageSourceMediaTypeImagePNG,
		sdk.Base64ImageSourceMediaTypeImageGIF, sdk.Base64ImageSourceMediaTypeImageWebP:
	default:
		return sdk.ImageBlockParam{}, errors.New("an image's media type is not jpeg, png, gif or webp")
	}
	src := sdk.Base64ImageSourceParam{Data: base64.StdEncoding.EncodeToString(img.Data), MediaType: mt}
	return sdk.ImageBlockParam{Source: sdk.ImageBlockParamSourceUnion{OfBase64: &src}, CacheControl: cc}, nil
}

// invalid returns a conversational.Error of kind InvalidRequest. Its cause is built from positions and fixed
// text, never from the request's content.
func invalid(format string, args ...any) error {
	return &conversational.Error{Kind: conversational.InvalidRequest, Err: fmt.Errorf("anthropic: "+format, args...)}
}
