// Package conversational is the provider-neutral core of conversational model access: the types a
// conversation is built from and the interface each provider adapter implements. A provider adapter
// lives in a package of its own and implements [Model]; a caller depends on this package alone.
// Package [go.vipengele.org/ai/conversational/core/conversationaltest] is a scripted Model for tests.
//
// # The conversation
//
// A [Request] holds a [Prompt] (the system prompt, ordered [Text] blocks), a [ToolSet] and the
// [Message]s so far, each a [Role] (user or assistant) and ordered [Content]. The content types are
// [Text], [ToolUse], [ToolResult], [Image] and [Reasoning], all used by value: a pointer to one is not
// recognised. [Content] is sealed, so an adapter handles exactly these types. Model settings
// (temperature, output limit, thinking) belong to the Model, not to the Request.
//
// [Request.Validate] checks the rules a provider would otherwise reject, and a Model calls it before
// any network call: the first message is from the user; every ToolUse is answered by a ToolResult in
// the next message and a ToolResult answers a ToolUse of the message before it; a ToolResult holds
// Text and Image only; tool names are unique.
//
// # Caching
//
// Text, ToolUse, ToolResult and Image carry a Cache mark: the item is part of the stable prefix the
// provider may cache. The marked items form a leading run, taken over the Prompt, the tools and the
// message content separately: an item marked after an unmarked one is invalid. [Reasoning] has no mark
// and never breaks the run. The content nested in a ToolResult is never marked; the mark belongs to
// the ToolResult. [NewToolSet] stable-partitions the tools, cacheable first, so a tool marked
// [Tool.Uncached] follows the others. The [Accumulator] and [ToolSet.Execute] produce unmarked content,
// so a caller marks the content of earlier turns as the conversation grows.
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
// stream. [Usage] counts input, output and cache tokens; the usage of the MessageStop is the
// cumulative total and replaces that of the MessageStart. A [StopReason] says why the model stopped;
// its constants are prefixed Stop, since StopToolUse would otherwise collide with the ToolUse type.
//
// # Encoding
//
// [EncodeMessage] and [EncodeResponse] write a [Message] and a [Response] as JSON in a {"v":1,…} envelope,
// and [DecodeMessage] and [DecodeResponse] read them back. Content is a tagged object whose type is
// text, tool_use, tool_result, image or reasoning. A ToolUse input is a JSON string of its exact text
// (nil is null, empty is ""), and image data and reasoning opaque data are base64, exact bytes (nil is
// null). Strings are JSON strings, so invalid UTF-8 bytes in a string field are replaced with U+FFFD, as
// in any JSON request to a provider; a decoded Message equals the original apart from the marks when
// its strings are valid UTF-8. The output is not HTML-escaped. The Cache marks are not encoded and decode false. Decoding builds values,
// never pointers; an unknown version is an [*UnsupportedVersionError], an unknown content type an
// [*UnknownContentError], and a [StopReason] it does not know decodes as written. [Usage] has json tags
// (input, output, cache_read, cache_write), so a record embedding it uses encoding/json directly.
//
// # Errors
//
// Every error a Model returns is an [*Error] whose [Kind] is one of RateLimited, Overloaded,
// Unauthenticated, InvalidRequest, ContextTooLong, Refused, Unavailable or Other. It carries the HTTP
// status, the provider's request id and, for a rate limit, RetryAfter. Its text never includes the
// text of a cause from an adapter or an SDK, which may quote the prompt; use errors.Is and errors.As on
// the cause. It does include the text of a cause this package makes, for a rule broken by a request, the
// settings, a tool use or the order of a stream, which holds no message content; that of a settings error
// can quote any part of the settings string.
//
// # Tools
//
// [NewTool] builds a typed tool whose input schema is generated from the Go type of its input with
// [go.vipengele.org/jsonschema]. [ToolSet.Execute] runs the ToolUses of an assistant message
// concurrently on at most 16 workers, which take the tool uses in message order (handlers may begin and run in any order), and returns the user message of
// their results. A failing tool reaches the model as a ToolResult with IsError set, not the caller.
// When the context is done before every tool has answered, Execute returns at once with the context's
// error and starts no tool use no worker has taken; a handler that ignores its context keeps running
// after that, and stopping it is the handler's affair.
//
// # Settings
//
// [ParseSettings] reads the string a caller hands an adapter to configure a model: `key=value;key=value`.
// It holds no secret: a credential reaches an adapter by its own options, never through the settings
// string. An adapter calls [Settings.Take] for each key it understands and then [Settings.Unused], so a
// misspelt key fails. The key `model` is the provider's own model id, verbatim.
// An adapter requires a key for the output limit, since providers disagree on its default.
package conversational
