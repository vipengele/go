// Package redaction decides what is sensitive in the vipengele platform and replaces it: one
// [Redaction] holds the rules an application chooses, a [Redactor] applies them to text, and a
// [Writer] applies them to the lines written through it (ADR-0054). A [Redaction] is built
// fluently from [NewRedaction], each method returning a new value, from the rule sets
// [Redaction.HTTP], [Redaction.Identity], [Redaction.Health] and [Redaction.Payment] and the rules a
// caller names with [Redaction.Keys], [Redaction.Prefixes] and [Redaction.Pattern]:
//
//	redaction.NewRedaction().HTTP().Payment().Prefixes("ghp_")
//
// [Redaction.With] merges two Redactions into one holding the rules of both, so an application
// can extend a base Redaction with the rules of a component. The rules apply in the order they
// were added and the first that claims a value wins, so where two rules claim the same key or
// overlapping text, the order of the merge decides which marker is written. The zero
// [Redaction] redacts nothing; every rule is opt-in.
//
// The value of a key of the Redaction, such as "Authorization" or "date_of_birth", is replaced
// whatever the letter case and separators of the key, under the Strategy of its Rule: by a marker
// that names the rule, such as "[REDACTED:credential]", by "*" for every rune ([Mask]), or by a
// share of the runes kept and the rest masked ([Partial]). Mask and Partial write the marker where
// the value is cut, runs past its secret, overlaps another Rule's match, lies inside a JSON property
// name, or a content rule claims what is kept. A match inside a property name takes its Rule's
// marker under every Strategy, which keeps JSON valid and never collides with a rewritten name; two
// distinct names one Rule claims share that marker, and so does a name already written as it. The configured token prefixes and value patterns are replaced in free text. A secret under any other key, with no known prefix and matching no pattern, is left as it
// is.
//
// Captured content of a known media type, such as a request body, goes to [Redactor.Content], which
// reads JSON as a document and refuses every other type, text included. A decoded value, such as
// an [net/http.Header], goes to [Redactor.Value], and a string or a list of strings to
// [Redactor.String] or [Redactor.Strings].
//
// A [Path] Rule names a JSON node by its key path, which text has none of, so
// [Redactor.JSONBytes], [Redactor.Value] and [Redactor.Content] apply it, and a
// [Writer] applies it to each complete line that is a JSON document; [Redactor.Text], [Redactor.JSON],
// [Redactor.String] and [Redactor.Strings] do not. JSONBytes, Value and
// Content return an error wrapping [ErrCannotRedact] for input they cannot judge, and a Writer
// replaces such a line whole by a marker.
//
// The text of an error can hold a credential in a URL, such as the query of a [net/url.Error]'s URL, where
// no key or prefix names it. [Error] returns the error with each message of its chain that may hold one
// withheld, and [ErrorText] does so for an error that is a string; both write "[redacted]". They need no
// Redaction, so a program calls them where the text of an error leaves by another way than a logger.
// [Redactor.Error] applies [Error] under [Redaction.HTTP].
//
// [Redaction.Identity] narrows two of its rules in free text, so ordinary diagnostics survive it.
// Its keys that are ordinary words, address, zip, phone, mobile and telephone, match as "Name:" only
// after the start of the text, a line break or a delimiter, so "Address: 1 Main St" is redacted and
// "IP address: 10.0.0.1" is not; as JSON object keys and through [Redactor.KeyMarker] they match as
// every key does. A qualified compound such as "shipping address", "home phone" or "zip code"
// matches as every key does, so "Shipping address: 1 Main St" is redacted; the qualifiers are a
// closed list, so "Recipient address:" after a word is left as it is. Its email pattern skips an
// address "://" precedes and an address a colon follows when its local part is exactly "git" or
// the text after the colon starts an scp path, a "/" within 256 bytes with only letters, digits
// and "._~-" before it, so the SSH remote in "git@github.com: Permission denied" and the scp
// remotes "deploy@host.example.com:/srv/app" and "deploy@host.example.com:org/repo.git" are left
// as they are; "alice@corp.com: password reset" and "alice@corp.com:primary;path=/inbox" are
// redacted. A non-git SSH refusal loses its user@host, "git" is never redacted before a colon,
// "alice@corp.com:pass/word" is kept as a path, an scp target with no slash,
// "deploy@host.example.com:file.txt", is redacted, and so is a first path segment 256 bytes or
// longer, or holding "+", "%", "@" or a non-ASCII byte.
//
// Redacting redacted text changes nothing: a marker is neither a token nor a key, a value pattern
// match inside a marker is left alone, and a match whose word boundary only a marker gives, such as
// the "y" of "xy" under the pattern \b[xy] once the "x" is redacted, is redacted in the same pass.
// A pass reads the line again for such matches at most as many times as there are Rules, so a run
// of them each needing the marker of the one before, longer than the number of Rules plus one,
// keeps its tail for a second redaction to find.
package redaction
