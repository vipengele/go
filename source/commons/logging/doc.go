// Package logging is the one implementation of log redaction in the vipengele platform, and the
// [Logger] every library takes: a [slog] logger that redacts secrets from every record before it
// leaves, and that never hands back the plain [slog.Logger] beneath it (ADR-0051).
//
// A Logger built by [New] from a destination writer has two layers of redaction, both built from
// one [redaction.Redaction]. A [slog.Handler] wrapper redacts the message and attributes of every
// record before the handler formats it, and a [redaction.Writer] beneath the handler redacts the
// lines it writes, along with any other text a caller writes to the same destination through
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
// "entry_point", the attribute "correlation_id" when the node has a Correlation ID, and each
// property set on the node or an ancestor. They are added before redaction,
// so a property whose name is a key of the [redaction.Redaction] is redacted as any attribute is,
// and they reach the Logger's handler and every downstream handler. A record written under a group
// carries them inside that group, and a record written under a context with no node carries none. A
// [slog.Logger] built over [Logger.Handler] adds them too. A record passing through another Logger,
// as a downstream handler, as the [slog] default under [Default] or through [Wrap], carries them
// once, because the nested Logger is entered beneath its enrichment. A handler of the caller's own
// that forwards a record it received to [Logger.Handler] has them added again, unredacted by the
// rules of the outer Logger, so it must not forward an enriched record there. A caller attribute
// keyed "execution_context", or named like a property, whether a record attribute, bound with With
// or inside an inline group, is redacted by the rules for its own key and written beside the
// execution context's attributes as [slog] writes any repeated key. The execution context's
// attributes are added after every attribute of the record and every bound attribute at their
// level, so a reader that keeps the last of repeated keys reads them.
//
// # Security context
//
// A record written under a context that holds a security context of
// go.vipengele.org/commons/securityctx carries the attributes securityctx.Attrs returns for it: the
// group "security_context" with the security context's "id", "principal_kind" and "principal_id",
// and nothing else of the principal, so no name, claim or credential reaches a record. The group is
// added by the same handler as the execution context's attributes, after them and on its own
// condition, so a record carries it whether or not its context holds an execution context node. It
// is added before redaction, reaches the Logger's handler and every downstream handler, is written
// once by nested Loggers, and is absent from a record written under a context with no security
// context, each as for the execution context's attributes. Its name is one
// go.vipengele.org/commons/execctx refuses as a property name, so no property collides with it.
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
// [redaction.Redaction] redacts nothing. The rules, and how they read text, are those of the
// package go.vipengele.org/commons/redaction:
//
//	redaction.NewRedaction().HTTP().Payment().Prefixes("ghp_")
//
// The value of an attribute whose key is a key of the Redaction, such as "Authorization" or
// "date_of_birth", is replaced whatever the letter case and separators of the key and at any group
// depth, by a marker that names the rule, such as "[REDACTED:credential]". The configured token
// prefixes and value patterns are replaced in the text of messages and values. A secret under any
// other key, with no known prefix and matching no pattern, is written as it is.
//
// Under [redaction.Redaction.HTTP], an attribute value that is an error, in a group, given to
// [Logger.With] or resolved from a [slog.LogValuer] too, is first replaced by what [redaction.Error]
// gives for it, so a URL in its text is written without its userinfo, query and fragment, for the
// Logger's handler and every downstream handler. An error whose text that changes is written as text,
// whatever other form it has. These are not read by that rule: a URL in the message or in a string, an
// error inside a slice, a map or a struct, and what the JSON, text or %+v form of an error holds beyond
// its Error text.
//
// A Redaction with no rule hands every value on as it is, so a handler beneath it still receives
// an error of its own type. Once a Redaction holds any rule, a value of kind [slog.KindAny] reaches
// the next and every downstream handler as rendered text, a string or a [encoding/json.RawMessage],
// so a handler that inspects the type of an error cannot rely on the typed value.
//
// # Path rules
//
// A [redaction.Path] Rule reads a record as the JSON object [slog.JSONHandler] writes for it: a group is
// an object under its name, an inline group adds no key and the message is the member "msg", so
// $.patient.name names the attribute "name" of the group "patient". The handler applies it to the
// message and the attributes in both formats, for the Logger's handler and every downstream handler.
//
// The writer beneath a Logger built by [New] applies it again to each complete line that is a JSON
// object or array, whatever wrote the line, as [redaction.Redactor.JSONBytes] redacts a JSON body.
// These are what a path Rule does not reach:
//
//   - A line the writer writes in pieces, because more than 64 KiB of it is held before its newline
//     arrives or because it is flushed part way. Its pieces are redacted by the name, prefix and
//     pattern Rules only. A record is written with its newline in one call, so this concerns raw output
//     written through [Logger.Writer].
//   - A line that is not one whole JSON document, such as plain text, a cut-off document or a document
//     with text after it.
//   - The members "time" and "level" the handler beneath writes itself, except in a JSON line that
//     passes through the writer: a path such as $.time finds nothing in the text format, through [Wrap]
//     or in a downstream handler.
//   - A group already opened on a handler given to [Wrap] or as a downstream handler. A path starts at
//     the root of the Logger, and a [slog.Handler] does not tell which groups it has open, so over
//     h.WithGroup("visit") the path $.patient.name names the attribute "name" of the Logger's group
//     "patient", and $.visit.patient.name finds nothing.
//
// # Content and headers
//
// [Content] and [Headers] log the body and the headers of a request, a response or a message under
// the rules of the Logger that writes them, so the code that holds a body needs no rules of its own:
//
//	log.DebugContext(ctx, "response received",
//		logging.Headers("headers", resp.Header),
//		logging.Content("body", resp.Header.Get("Content-Type"), body))
//
// A path Rule is matched from the root of the body. A body the rules cannot judge is left out, with its
// length written under "body_size", and a header they cannot redact reliably is written as "******".
// The Logger's handler and every downstream handler receive only what is left.
//
// Which rules a Logger has is the developer's choice, and a Logger with none, that of [Default] and
// [Discard] included, writes bodies and headers as given, credentials and personal data with them.
// Give the Logger a [redaction.Redaction] that names what is sensitive before logging either. Under
// [Default], a [slog] default that is the handler of a Logger applies its own rules to them.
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
