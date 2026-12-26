// Package conversational is the provider-neutral core of conversational model access: the request,
// response, stream and tools of a conversation and the interface each provider adapter implements. A
// provider adapter lives in a package of its own and implements [Model].
// Package [go.vipengele.org/ai/conversational/core/conversationaltest] is a scripted Model for tests.
//
// What every AI seam shares is package ai, [go.vipengele.org/ai/core]: content, the prompt, messages
// and their stored form, token usage, model settings, a model's description of itself and the error. A
// caller imports it beside this package.
//
// # The conversation
//
// A Request holds an ai.Prompt (the system prompt), a [ToolSet] and the ai.Messages so far. Model
// settings (temperature, output limit, thinking) belong to the Model, not to the Request.
//
// [Request.Validate] checks the rules a provider would otherwise reject, and a Model calls it before
// any network call: the first message is from the user; every ai.ToolUse is answered by an ai.ToolResult
// in the next message and an ai.ToolResult answers an ai.ToolUse of the message before it; an
// ai.ToolResult holds ai.Text and ai.Image only; tool names are unique.
//
// # Caching
//
// The marked items of a Request form a leading run, taken over the Prompt, the tools and the message
// content separately: an item marked after an unmarked one is invalid. ai.Reasoning has no mark and never
// breaks the run. The content nested in an ai.ToolResult is never marked. [NewToolSet] stable-partitions
// the tools, cacheable first, so a tool marked [Tool.Uncached] follows the others. The [Accumulator] and
// [ToolSet.Execute] produce unmarked content, so a caller marks the content of earlier turns as the
// conversation grows.
//
// # Streaming
//
// [Model.Stream] returns an iterator of [Event] and error pairs. A response is one [MessageStart],
// then for each block a [BlockStart], [BlockDelta]s and a [BlockStop], then one [MessageStop]; Index
// names the block. The deltas are [TextDelta], [ToolInputDelta], [ReasoningDelta] and [OpaqueDelta].
// A request that fails before any event yields exactly one (nil, err); an error after events ends the
// stream. Leaving the range loop early cancels the stream before the loop statement returns.
//
// An [Accumulator] folds events into a [Response], and [Collect] and [Complete] do so for a whole
// stream. The ai.Usage of the MessageStop is the cumulative total and replaces that of the
// MessageStart. A [StopReason] says why the model stopped; its constants are prefixed Stop, since StopToolUse would otherwise collide with the ai.ToolUse type.
//
// # Encoding
//
// [EncodeResponse] writes a [Response] as JSON in a {"v":1,…} envelope, and [DecodeResponse] reads it
// back. Its message is encoded as ai.EncodeMessageBody does, and ai.Usage has json tags. An unknown
// version is an ai.UnsupportedVersionError, an unknown content type an ai.UnknownContentError, and a
// [StopReason] it does not know decodes as written. A Message alone is stored with ai.EncodeMessage.
//
// # Errors
//
// Every error a Model returns is an *ai.Error. The causes this package makes, for a rule broken by a
// request, a tool use or the order of a stream, are marked with ai.Printable and so appear in the error's
// text; they hold no message content.
//
// # Tools
//
// [NewTool] builds a typed tool whose input schema is generated from the Go type of its input with
// [go.vipengele.org/jsonschema]. [ToolSet.Execute] runs the ai.ToolUse blocks of an assistant message
// concurrently on at most 16 workers, which take the tool uses in message order (handlers may begin and run in any order), and returns the user message of
// their results. A failing tool reaches the model as an ai.ToolResult with IsError set, not the caller.
// When the context is done before every tool has answered, Execute returns at once with the context's
// error and starts no tool use no worker has taken; a handler that ignores its context keeps running
// after that, and stopping it is the handler's affair.
package conversational
