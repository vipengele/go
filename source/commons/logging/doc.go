// Package logging is the one implementation of log redaction in the vipengele platform, and the
// [Logger] every library takes: a [slog] logger that redacts secrets from every record before it
// leaves, and that never hands back the plain [slog.Logger] beneath it (ADR-0051).
//
// A Logger built by [New] from a destination writer has two layers of redaction, both built from
// one [Redaction]. A [slog.Handler] wrapper redacts the message and attributes of every record
// before the handler formats it, and a [RedactingWriter] beneath the handler redacts the lines it
// writes, along with any other text a caller writes to the same destination through
// [Logger.Writer]. A Logger built by [Wrap] around an existing handler has the handler layer only,
// because the writer beneath an arbitrary handler is not known.
//
// A Logger hands each record, once redacted, to its downstream handlers as well, such as a log
// exporter. A downstream handler is given when the Logger is built or added later with
// [Logger.AddDownstream], and never sees an unredacted attribute. Redacting a record that is
// already redacted changes nothing, so a Logger may sit over a handler that redacts already, as
// [Default] does over a [slog] default that redacts.
//
// # Execution context
//
// Every record is written with a context: a Logger has [Logger.Log], [Logger.LogAttrs] and the
// methods [Logger.DebugContext], [Logger.InfoContext], [Logger.WarnContext] and
// [Logger.ErrorContext], and no method that writes without one. A record written under a context
// that holds an execution context node of go.vipengele.org/commons/execctx carries the attributes
// execctx.Attrs returns for it: the group "execution_context" with the node's "id", "chain" and
// "entry_point", and each property set on the node or an ancestor. They are added before
// redaction, so a property whose name is a key of the [Redaction] is redacted as any attribute
// is, and they reach the Logger's handler and every downstream handler. A record written under a
// group carries them inside that group, and a record written under a context with no node carries
// none. A [slog.Logger] built over [Logger.Handler] adds them too. A record passing through
// another Logger, as a downstream handler, as the [slog] default under [Default] or through
// [Wrap], carries them once, because the nested Logger is entered beneath its enrichment. A
// handler of the caller's own that forwards a record it received to [Logger.Handler] has them
// added again, unredacted by the rules of the outer Logger, so it must not forward an enriched
// record there. A caller attribute keyed "execution_context", or named like a property, whether a
// record attribute, bound with With or inside an inline group, is redacted by the rules for its
// own key and written beside the execution context's attributes as [slog] writes any repeated
// key. The execution context's attributes are added after every attribute of the record and every
// bound attribute at their level, so a reader that keeps the last of repeated keys reads them.
//
// # Field names
//
// Attribute keys are lower-case, short and stable across calls, so a log query written against one
// call site finds the others.
//
//   - Related fields go in a [slog.Group]: "http.status", not "http_status".
//   - The error goes under "err".
//   - A duration goes under "elapsed" as a [time.Duration].
//   - A message is constant. Variable data goes in attributes, so a test asserts on the message and
//     on the keys without parsing text.
//
// Redaction is a backstop, not permission to log secrets, and every rule of it is opt-in: the zero
// [Redaction] redacts nothing. A Redaction is built fluently from [NewRedaction], each method
// returning a new value, from the rule sets [Redaction.HTTP], [Redaction.Identity],
// [Redaction.Health] and [Redaction.Payment] and the rules a caller names with [Redaction.Keys],
// [Redaction.Prefixes] and [Redaction.Pattern]:
//
//	logging.NewRedaction().HTTP().Payment().Prefixes("ghp_")
//
// [Redaction.With] merges two Redactions into one holding the rules of both, so an application
// can extend a base Redaction with the rules of a component, in either order.
//
// The value of an attribute whose key is a key of the Redaction, such as "Authorization" or
// "date_of_birth", is replaced whatever the letter case and separators of the key and at any group
// depth, by a marker that names the rule, such as "[REDACTED:credential]". The configured token
// prefixes and value patterns are replaced in the text of messages and values. A secret under any
// other key, with no known prefix and matching no pattern, is written as it is.
//
// [Redaction.Identity] narrows two of its rules in free text, so ordinary diagnostics survive it.
// Its keys that are ordinary words, address, zip, phone, mobile and telephone, match as "Name:" only
// after the start of the text, a line break or a delimiter, so "Address: 1 Main St" is redacted and
// "IP address: 10.0.0.1" is not; as attribute keys and JSON object keys they match as every key
// does. A qualified compound such as "shipping address", "home phone" or "zip code" matches as
// every key does, so "Shipping address: 1 Main St" is redacted; the qualifiers are a closed list,
// so "Recipient address:" after a word is written as it is. Its email pattern skips an address "://" precedes and an address a
// colon follows when its local part is exactly "git" or the text after the colon starts an scp
// path, a "/" within 256 bytes with only letters, digits and "._~-" before it, so the SSH remote in
// "git@github.com: Permission denied" and the scp remotes "deploy@host.example.com:/srv/app" and
// "deploy@host.example.com:org/repo.git" are written as they are; "alice@corp.com: password reset" and
// "alice@corp.com:primary;path=/inbox" are redacted. A non-git SSH refusal loses its user@host,
// "git" is never redacted before a colon, "alice@corp.com:pass/word" is kept as a path, an scp
// target with no slash, "deploy@host.example.com:file.txt", is redacted, and so is a first path segment 256 bytes or longer,
// or holding "+", "%", "@" or a non-ASCII byte.
//
// A Redaction with no rule hands every value on as it is, so a handler beneath it still receives
// an error of its own type. Once a Redaction holds any rule, a value of kind [slog.KindAny] reaches
// the next and every downstream handler as rendered text, a string or a [encoding/json.RawMessage],
// so a handler that inspects the type of an error cannot rely on the typed value.
//
// # Levels
//
//   - debug is detail only a developer diagnosing a problem wants.
//   - info is a state change the user asked for or would expect to be told about.
//   - warn is something recoverable that the user might want to fix.
//   - error is an operation that failed. It is logged once, where it is handled, and not at every
//     layer it passes through.
//
// Tests assert on records with the package go.vipengele.org/commons/logging/logtest.
package logging
