// Package ai holds the types that every seam to an AI model shares, whatever the capability. It has no
// provider SDK and requires the standard library only.
//
// # Content
//
// A [Prompt] is the system prompt, ordered [Text] blocks. A [Message] is a [Role] (user or assistant)
// and ordered [Content]. The content types are [Text], [ToolUse], [ToolResult], [Image] and
// [Reasoning], all used by value: a pointer to one is not recognised. [Content] is sealed, so an adapter
// handles exactly these types.
//
// # Caching
//
// Text, ToolUse, ToolResult and Image carry a Cache mark: the item is part of the stable prefix the
// provider may cache, and [IsCacheable] reads it. The marked items of a Prompt form a leading run, which
// [Prompt.Validate] checks. [Reasoning] has no mark. The content nested in a ToolResult is never marked;
// the mark belongs to the ToolResult.
//
// # Usage and description
//
// [Usage] counts input, output and cache tokens. A model that can say which provider, model id and
// settings it runs with implements [Describer], and [Describe] asks any value for that.
//
// # Errors
//
// A failure is an [*Error] whose [Kind] is one of RateLimited, Overloaded, Unauthenticated,
// InvalidRequest, ContextTooLong, Refused, Unavailable or Other. It carries the HTTP status, the
// provider's request id and, for a rate limit, RetryAfter. Its text never includes the text of a cause
// from an adapter or an SDK, which may quote the prompt; use errors.Is and errors.As on the cause. It
// does include the text of a cause this package makes, for a rule broken by a prompt or the settings,
// which holds no prompt content; that of a settings error can quote any part of the settings string.
//
// # Settings
//
// [ParseSettings] reads the string a caller hands an adapter to configure a model: `key=value;key=value`.
// It holds no secret: a credential reaches an adapter by its own options, never through the settings
// string. An adapter calls [Settings.Take] for each key it understands and then [Settings.Unused], so a
// misspelt key fails. The key `model` is the provider's own model id, verbatim.
// An adapter requires a key for the output limit, since providers disagree on its default.
package ai
