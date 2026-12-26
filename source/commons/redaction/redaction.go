package redaction

import (
	"fmt"
	"regexp"
	"slices"
)

// Redaction names what a [Redactor] redacts: an ordered list of [Rule]s. It is an immutable value:
// every method returns a new Redaction and leaves its receiver as it was, so a base shared by
// several loggers can be extended for one of them without reaching the others. The zero
// Redaction, which [NewRedaction] returns, is valid and redacts nothing; every rule is opt-in.
// Adding a Policy, [Redaction.HTTP], [Redaction.Identity], [Redaction.Health] or
// [Redaction.Payment], to a Redaction that holds it adds nothing.
//
// The Rules are applied in the order they were added, and the first Rule that claims something
// wins. A field is claimed whole by the first name Rule that names it, before any prefix or
// pattern Rule reads the text, so a name that a Policy and [Redaction.Keys] both hold takes the
// marker of the one added first. Inside one string, prefix and pattern Rules are applied in order:
// each Rule matches the string as it is and takes the bytes of its matches that no earlier Rule
// took, so where two Rules' matches overlap the earlier Rule's marker covers the overlap and the
// later Rule's marker the rest of its match. Of two overlapping matches of one Rule the one that
// starts first is redacted, and of two that start together the longer.
//
// A name Rule matches a field name. The value of an attribute whose key is one, at any group
// depth, the value after "Name:" in text, and the value of the key "Name" in JSON are rewritten under
// the Rule's Strategy.
// Names match normalised: in any letter case and ignoring "_", "-", "'", spaces and camelCase
// boundaries, so date_of_birth, dateOfBirth, Date-Of-Birth and "date of birth" are one name. A
// name matches only whole: after the start of the line, a quote or another byte that is neither a
// word character nor "-", or, inside a JSON string, the escape \n, \r or \t, so
// "X-Authorization: v" and {"X-Cookie":"v"} are not the names Authorization and Cookie. The names
// of [Redaction.Identity] that are ordinary words match as "Name:" in text after fewer bytes, as
// it describes.
//
// A prefix Rule matches a token prefix, such as "ghp_". The prefix followed by a run of the
// characters [A-Za-z0-9_+/=.~-] becomes the prefix followed by the token rewritten under the
// Rule's Strategy; a prefix with none of those characters after it is left alone. A rewriting
// Strategy also takes "*" as a token character, so the output of a second pass is read as the
// same token.
//
// A pattern Rule matches a secret in free text: in messages, in string attribute values and in
// the lines a [Writer] writes. A match is rewritten under the Rule's Strategy. A match inside a
// marker, or one that a validator refuses, is left alone.
//
// A Rule's Strategy is [Marker], [Mask] or [Partial]. Marker replaces the value with the Rule's
// marker. Mask replaces every rune with "*". Partial keeps floor(0.3n) of the n runes, the front
// ones only when n is 2 or less, else ceil of them at the front and floor at the end, and masks the
// rest. Mask and Partial write the Rule's marker instead where the value is cut, runs past its
// secret, overlaps another Rule's match, is not one a content Rule leaves alone in what is kept, or
// lies inside a JSON property name.
//
// The marker of a rule of [Redaction.HTTP], [Redaction.Identity], [Redaction.Health],
// [Redaction.Payment] and [Redaction.Pattern] is typed, "[REDACTED:<tag>]", with tag the short
// name of the rule, such as "credential", "ssn" or "card"; that of [Redaction.Keys] and
// [Redaction.Prefixes] is "[REDACTED]". Redacting text twice gives the text redacted once, whatever the Strategy.
//
// A line of text is read by its shape, whatever the log format. A line that is a JSON object or
// array, starting with "{" or "[" after any leading white space, is read as JSON: the value after
// "Name:" inside a string, and the string value of the key "Name", end at the closing unescaped
// quote. A value of the key "Name" of any other type is replaced whole, so the line stays valid
// JSON: under Marker it becomes the marker as a JSON string; under Mask and Partial a number
// becomes its digits rewritten as a JSON string, an array an array with each element replaced the
// same way, each string and number rewritten and each object, boolean and null the marker, and an
// object, a boolean or null the marker as a JSON string. The key is recognised when it is written
// as the plain string "Name", with no escape in it. A pattern match outside a JSON string is
// redacted only when it is a whole number, which becomes the marker as a JSON string under Marker
// and its digits rewritten as a JSON string under Mask and Partial. A prefix or pattern match
// inside a JSON property name, a string followed by a colon, takes the Rule's marker under every
// Strategy, which keeps the line valid JSON and never collides with a rewritten name: rewritten, a
// name could become the starred name of another property, and a parser would keep only one of
// them. The marker is not unique: two distinct names one Rule claims share it, and so does a name
// the line already holds that is that marker, as they do under Marker.
// [Redactor.Name] redacts an attribute or group name the same way. Any other line is read as plain text: the value after
// "Name:", and after the quoted key form `"Name":` of a JSON fragment, runs to the end of the line.
//
// A Redaction is safe for concurrent use.
type Redaction struct {
	rules []Rule
}

// NewRedaction returns the zero [Redaction], which redacts nothing.
func NewRedaction() Redaction { return Redaction{} }

// Add returns r with rule added after its Rules.
func (r Redaction) Add(rule Rule) Redaction { return r.add(rule) }

// add returns r with rules added after its Rules, leaving out a Rule of a Policy r holds already.
// The result shares no backing array with r.
func (r Redaction) add(rules ...Rule) Redaction {
	out := slices.Clone(r.rules)
	for _, rule := range rules {
		if rule.id != "" && slices.ContainsFunc(out, func(o Rule) bool { return o.id == rule.id }) {
			continue
		}
		out = append(out, rule)
	}
	return Redaction{rules: out}
}

// HTTP returns r with the HTTP credentials added: the keys Authorization, Proxy-Authorization,
// Cookie and Set-Cookie, and the prefixes "Bearer " and "Basic ", the scheme in any letter case, as
// HTTP reads it. Their Strategy is Marker, with the marker "[REDACTED:credential]".
//
// It also holds the rule for a URL credential in the text of an error, a userinfo, query or fragment,
// which [Redactor.Error] applies as [Error] describes and a logger of
// go.vipengele.org/commons/logging to each attribute value that is an error. That rule is no Rule of
// the list: it reads the chain of an error, which text has none of, so a URL credential in a string is
// left as it is.
func (r Redaction) HTTP() Redaction { return r.add(httpPolicy()...) }

// Identity returns r with personal identity data added: the keys of a social security number
// (ssn), a date of birth (dob), a phone number (phone), an email address (email), a postal address
// (address), a passport (passport), a driver's licence (licence), a national id (national-id) and
// a tax id (tax-id), and the value patterns of an email address and of a US social security
// number, ddd-dd-dddd with an area, group and serial the SSA issues, in that order. The tag of
// each rule is in parentheses.
//
// The keys that are ordinary words, address, zip, phone, mobile and telephone, match as "Name:" in
// text only after the start of the text, a line break, a JSON escape or a byte that is neither a word character,
// "-" nor white space, with any white space between it and the key, so "Address: 1 Main St" and
// ", phone: 555" are redacted and "listen address: 0.0.0.0:8080" and "IP address: 10.0.0.1" are
// not. As an attribute key and as a JSON object key they match as every key does. A qualified
// compound, such as "shipping address", "home phone" or "zip code", is an ordinary key and matches
// as every key does, after a word too, so "Shipping address: 1 Main St" is redacted. The qualifiers
// are a closed list: "Recipient address:" and "Emergency phone:" after a word are written as they
// are, and the IP, MAC, listen, bind, remote and server addresses are deliberately not keys.
//
// An email address matched by the value pattern is not redacted when "://" precedes it, the user of
// a URL, or when a colon follows it and its local part is exactly "git", the service account of an
// SSH remote, or the text after the colon starts an scp path: a "/" within 256 bytes with only
// letters, digits and "._~-" before it. "git@github.com: Permission denied", "deploy@host.example.com:/srv/app",
// "deploy@host.example.com:org/repo.git" and "deploy@host.example.com:~/x" are written as they are, and "bob@example.org: sent",
// "alice@corp.com:hunter2", "alice@corp.com:primary;path=/inbox" and "deploy@host.example.com:file.txt" are
// redacted. Residuals: an SSH refusal of another user, "alice@server.example.com: Permission
// denied", loses its user@host; an address whose local part is "git" is never redacted before a
// colon; "alice@corp.com:pass/word" and "alice@corp.com:notes/2024" are written as they are, read
// as a path; a first path segment 256 bytes or longer, or holding "+", "%", "@" or a non-ASCII
// byte is redacted.
func (r Redaction) Identity() Redaction { return r.add(identityPolicy()...) }

// Health returns r with health data added: the keys of a patient name (patient), a medical record
// number (mrn), a diagnosis (diagnosis), an insurance member or policy id (insurance) and a date of
// service (service-date). The tag of each rule is in parentheses. Health data has no value
// pattern.
func (r Redaction) Health() Redaction { return r.add(healthPolicy()...) }

// Payment returns r with payment data added: the keys of a card number (card), a card security
// code (cvv), an expiry date (expiry), an IBAN (iban), an account or routing number (account) and a
// balance (balance), and the value patterns of an IBAN, in upper case, unbroken or in groups of
// four, with a valid mod-97 checksum, and of a card number, 13 to 19 digits with single spaces or
// dashes between them, the prefix of a card issuer and a valid Luhn check digit, in that order.
// The tag of each rule is in parentheses. A card number joined by a space or a dash to other digit
// groups, such as one followed by its security code, is found inside that run of groups, and the
// digits around it are left as they are.
func (r Redaction) Payment() Redaction { return r.add(paymentPolicy()...) }

// Keys returns r with a name Rule of the field names added, matched as every name is; their
// marker is "[REDACTED]". An empty name is ignored.
func (r Redaction) Keys(names ...string) Redaction {
	return r.add(NewRule(Name(names...), Marker("")))
}

// Prefixes returns r with a prefix Rule of the token prefixes added, matched in the letter case
// they are written in; their marker is "[REDACTED]", written after the prefix. An empty prefix is
// ignored.
func (r Redaction) Prefixes(prefixes ...string) Redaction {
	return r.add(NewRule(Prefix(prefixes...), Marker("")))
}

// Pattern returns r with a pattern Rule of re added, its marker "[REDACTED:<name>]". A match of re
// is redacted when validate reports true for it, or always when validate is nil; validate may be
// called from several goroutines at once, and gives the same answer for the same match on every
// call, as a [Redactor] caches the names it redacts. A match that holds a quote or a backslash is not
// redacted in a JSON line, as it would cross the bounds of a string. Pattern panics when re is nil
// or name is not a lower-case letter or digit followed by lower-case letters, digits, ".", "_" or
// "-".
func (r Redaction) Pattern(name string, re *regexp.Regexp, validate func(match string) bool) Redaction {
	if re == nil || !tagPattern.MatchString(name) {
		panic(fmt.Sprintf("redaction: invalid redaction pattern %q", name))
	}
	return r.add(NewRule(Pattern(re, validate), Marker(name)))
}

// With returns r with every Rule of other added after its own, in other's order, leaving out a
// Rule of a Policy r holds already. Like the other methods it leaves r and other as they were.
// Where a Rule of r and a Rule of other claim the same thing, r.With(other) and other.With(r)
// differ, as the first Rule wins.
func (r Redaction) With(other Redaction) Redaction { return r.add(other.rules...) }

// tagPattern matches a tag a [Strategy] may carry, markerPattern a marker of any rule and
// markerAtStart a marker at the start of a text. A tag holds no byte that needs escaping in a JSON
// string or ends a marker.
var (
	tagPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	markerPattern = regexp.MustCompile(`\[REDACTED(?::[a-z0-9][a-z0-9._-]*)?\]`)
	markerAtStart = regexp.MustCompile(`^` + markerPattern.String())
)
