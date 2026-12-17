package logging

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Redaction names what a [Logger] redacts. It is an immutable value: every method returns a new
// Redaction and leaves its receiver as it was, so a base shared by several loggers can be
// extended for one of them without reaching the others. The zero Redaction, which [NewRedaction]
// returns, is valid and redacts nothing; every rule is opt-in. The methods add to each other in
// any order, and calling one twice adds nothing.
//
// A rule is a key, a prefix or a value pattern.
//
// A key is a field name. The value of an attribute whose key is one, at any group depth, the value
// after "Name:" in text, and the value of the key "Name" in JSON become a marker. Keys match
// normalised: in any letter case and ignoring "_", "-", "'", spaces and camelCase boundaries, so
// date_of_birth, dateOfBirth, Date-Of-Birth and "date of birth" are one key. A key matches only the
// whole name: after the start of the line, a quote or another byte that is neither a word
// character nor "-", or, inside a JSON string, the escape \n, \r or \t, so "X-Authorization: v" and
// {"X-Cookie":"v"} are not the keys Authorization and Cookie. The keys of [Redaction.Identity]
// that are ordinary words match as "Name:" in text after fewer bytes, as it describes.
//
// A prefix is a token prefix, such as "ghp_". The prefix followed by a run of the characters
// [A-Za-z0-9_+/=.~-] becomes the prefix followed by a marker; a prefix with none of those
// characters after it is left alone.
//
// A value pattern matches a secret in free text: in messages, in string attribute values and in
// the lines a [RedactingWriter] writes. A match becomes a marker. A match inside a marker, or one
// that a validator refuses, is left alone.
//
// The marker of a rule of [Redaction.HTTP], [Redaction.Identity], [Redaction.Health],
// [Redaction.Payment] and [Redaction.Pattern] is typed, "[REDACTED:<tag>]", with tag the short
// name of the rule, such as "credential", "ssn" or "card"; that of [Redaction.Keys] and
// [Redaction.Prefixes] is "[REDACTED]". A name that is a key of a rule set and of
// [Redaction.Keys] takes the rule set's marker. Redacting text twice gives the text redacted once.
//
// A line of text is read by its shape, whatever the log format. A line that is a JSON object or
// array, starting with "{" or "[" after any leading white space, is read as JSON: the value after
// "Name:" inside a string, and the string value of the key "Name", end at the closing unescaped
// quote, and a value of the key "Name" of any other type, an array, an object, a number, a boolean
// or null, becomes the marker as a JSON string whole, so the line stays valid JSON. The key is
// recognised when it is written as the plain string "Name", with no escape in it. A value pattern
// match outside a JSON string is redacted only when it is a whole number, which becomes the marker
// as a JSON string. Any other line is read as plain text: the value after "Name:", and after the
// quoted key form `"Name":` of a JSON fragment, runs to the end of the line.
//
// A Redaction is safe for concurrent use.
type Redaction struct {
	sets     ruleSet
	keys     []string
	prefixes []string
	patterns []valueRule
}

// NewRedaction returns the zero [Redaction], which redacts nothing.
func NewRedaction() Redaction { return Redaction{} }

// HTTP returns r with the HTTP credentials added: the keys Authorization, Proxy-Authorization,
// Cookie and Set-Cookie, and the prefixes "Bearer " and "Basic ", the scheme in any letter case, as
// HTTP reads it. Their marker is "[REDACTED:credential]".
func (r Redaction) HTTP() Redaction { r.sets |= setHTTP; return r }

// Identity returns r with personal identity data added: the keys of a social security number
// (ssn), a date of birth (dob), a phone number (phone), an email address (email), a postal address
// (address), a passport (passport), a driver's licence (licence), a national id (national-id) and
// a tax id (tax-id), and the value patterns of a US social security number, ddd-dd-dddd with an
// area, group and serial the SSA issues, and of an email address. The tag of each rule is in
// parentheses.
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
func (r Redaction) Identity() Redaction { r.sets |= setIdentity; return r }

// Health returns r with health data added: the keys of a patient name (patient), a medical record
// number (mrn), a diagnosis (diagnosis), an insurance member or policy id (insurance) and a date of
// service (service-date). The tag of each rule is in parentheses. Health data has no value
// pattern.
func (r Redaction) Health() Redaction { r.sets |= setHealth; return r }

// Payment returns r with payment data added: the keys of a card number (card), a card security
// code (cvv), an expiry date (expiry), an IBAN (iban), an account or routing number (account) and a
// balance (balance), and the value patterns of a card number, 13 to 19 digits with single spaces or
// dashes between them, the prefix of a card issuer and a valid Luhn check digit, and of an IBAN, in
// upper case, unbroken or in groups of four, with a valid mod-97 checksum. The tag of each rule is
// in parentheses. A card number joined by a space or a dash to other digit groups, such as one
// followed by its security code, is found inside that run of groups, and the digits around it are
// left as they are.
func (r Redaction) Payment() Redaction { r.sets |= setPayment; return r }

// Keys returns r with the field names added, matched as every key is; their marker is
// "[REDACTED]". An empty name is ignored.
func (r Redaction) Keys(names ...string) Redaction {
	r.keys = slices.Concat(r.keys, names)
	return r
}

// Prefixes returns r with the token prefixes added, matched in the letter case they are written
// in; their marker is "[REDACTED]", written after the prefix. An empty prefix is ignored.
func (r Redaction) Prefixes(prefixes ...string) Redaction {
	r.prefixes = slices.Concat(r.prefixes, prefixes)
	return r
}

// Pattern returns r with the value pattern re added, its marker "[REDACTED:<name>]". A match of re
// is redacted when validate reports true for it, or always when validate is nil; validate may be
// called from several goroutines at once. A match that holds a quote or a backslash is not
// redacted in a JSON line, as it would cross the bounds of a string. Pattern panics when re is nil
// or name is not a lower-case letter or digit followed by lower-case letters, digits, ".", "_" or
// "-".
func (r Redaction) Pattern(name string, re *regexp.Regexp, validate func(match string) bool) Redaction {
	if re == nil || !tagPattern.MatchString(name) {
		panic(fmt.Sprintf("logging: invalid redaction pattern %q", name))
	}
	r.patterns = slices.Concat(r.patterns, []valueRule{{tag: name, re: re, validate: validate}})
	return r
}

// With returns r with every rule of other added: its rule sets, keys, prefixes and value patterns.
// Like the other methods it leaves r and other as they were, and r.With(other) redacts what
// other.With(r) does; merging a Redaction into one that holds it already adds nothing.
func (r Redaction) With(other Redaction) Redaction {
	r.sets |= other.sets
	r.keys = slices.Concat(r.keys, other.keys)
	r.prefixes = slices.Concat(r.prefixes, other.prefixes)
	r.patterns = slices.Concat(r.patterns, other.patterns)
	return r
}

// tagPattern matches a tag a [Redaction.Pattern] may carry, and markerPattern a marker of any rule.
// A tag holds no byte that needs escaping in a JSON string or ends a marker.
var (
	tagPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	markerPattern = regexp.MustCompile(`\[REDACTED(?::[a-z0-9][a-z0-9._-]*)?\]`)
)

// marker returns the marker of a rule with tag, "[REDACTED]" for the empty tag.
func marker(tag string) string {
	if tag == "" {
		return redacted
	}
	return "[REDACTED:" + tag + "]"
}

// ruleSet is a set of the rule sets a [Redaction] holds.
type ruleSet uint8

const (
	setHTTP ruleSet = 1 << iota
	setIdentity
	setHealth
	setPayment
)

// keyRule is a tag and the field names it is the tag of.
type keyRule struct {
	tag   string
	names []string
}

// valueRule is a value pattern: a match of re that validate accepts, or every match when validate
// is nil, becomes the marker of tag. A rule with find redacts, for a match s[start:end] of re, the
// spans find returns, and ignores validate; find also returns the end of the text it covered, and
// a later match of re that starts before that end is not passed to it again.
type valueRule struct {
	tag      string
	re       *regexp.Regexp
	validate func(string) bool
	find     func(s string, start, end int) (spans [][2]int, covered int)
}

// credentialTag is the tag of the HTTP rules.
const credentialTag = "credential"

// httpPrefixes returns the prefixes of [Redaction.HTTP], which match in any letter case.
func httpPrefixes() []string { return []string{"Bearer ", "Basic "} }

// The value patterns of the rule sets; each match is checked by its validator.
var (
	ssnPattern   = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	emailPattern = regexp.MustCompile(
		`\b[A-Za-z0-9][A-Za-z0-9._%+-]*@[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)*\.[A-Za-z]{2,}\b`)
	cardPattern = regexp.MustCompile(`\b\d(?:[ -]?\d){12,18}\b`)
	ibanPattern = regexp.MustCompile(`\b[A-Z]{2}\d{2}(?:[A-Z0-9]{11,30}|(?: [A-Z0-9]{4}){2,7}(?: [A-Z0-9]{1,3})?)\b`)
)

// builtin is a rule set: the keys and value patterns of the method of a [Redaction] that adds it.
// words are the names among its keys that are ordinary words, which a "Name:" in text matches only
// after a delimiter, so a sentence that uses the word is not a key.
type builtin struct {
	set    ruleSet
	keys   []keyRule
	values []valueRule
	words  []string
}

// builtins returns the rule sets, in the order a name that two of them share takes its tag from:
// the later one.
func builtins() []builtin {
	return []builtin{
		{set: setHTTP, keys: []keyRule{
			{credentialTag, []string{"Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie"}},
		}},
		{set: setIdentity, keys: []keyRule{
			{"ssn", []string{"ssn", "social security number"}},
			{"dob", []string{"date of birth", "dob", "birth date"}},
			{"phone", []string{"phone", "phone number", "mobile", "telephone",
				"home phone", "work phone", "mobile phone", "cell phone", "customer phone", "contact phone",
				"mobile number", "cell number", "telephone number"}},
			{"email", []string{"email", "email address"}},
			{"address", []string{"address", "street address", "postal code", "zip",
				"home address", "shipping address", "billing address", "mailing address", "postal address",
				"delivery address", "residential address", "customer address", "zip code", "postcode"}},
			{"passport", []string{"passport", "passport number"}},
			{"licence", []string{"driver's licence", "driver's license", "driver licence", "driver license"}},
			{"national-id", []string{"national id"}},
			{"tax-id", []string{"tax id"}},
		}, values: []valueRule{
			{tag: "ssn", re: ssnPattern, validate: validSSN},
			{tag: "email", re: emailPattern, find: findEmail},
		}, words: []string{"address", "zip", "phone", "mobile", "telephone"}},
		{set: setHealth, keys: []keyRule{
			{"patient", []string{"patient name", "patient"}},
			{"mrn", []string{"mrn", "medical record number"}},
			{"diagnosis", []string{"diagnosis"}},
			{"insurance", []string{"insurance id", "member id", "policy number"}},
			{"service-date", []string{"date of service"}},
		}},
		{set: setPayment, keys: []keyRule{
			{"card", []string{"card number", "pan", "credit card"}},
			{"cvv", []string{"cvv", "cvc", "security code"}},
			{"expiry", []string{"expiry"}},
			{"iban", []string{"iban"}},
			{"account", []string{"account number", "routing number"}},
			{"balance", []string{"balance"}},
		}, values: []valueRule{
			{tag: "card", re: cardPattern, find: findCards},
			{tag: "iban", re: ibanPattern, validate: validIBAN},
		}},
	}
}

// keySeparators are the bytes a normalised key ignores, and keySeparatorClass the character
// class of a run of them in a key's pattern.
const (
	keySeparators     = "_-' "
	keySeparatorClass = `[_\-' ]*`
)

// normaliseKey returns name in lower case without the bytes of [keySeparators], so names that
// differ only in letter case, separators and camelCase boundaries normalise alike.
func normaliseKey(name string) string {
	return strings.Map(func(c rune) rune {
		if strings.ContainsRune(keySeparators, c) {
			return -1
		}
		return c
	}, strings.ToLower(name))
}

// keyPattern returns the case-insensitive pattern of the normalised key k: its characters with any
// run of separators between them, so the pattern matches exactly the spellings that normalise to
// k, separators at either end aside.
func keyPattern(k string) string {
	chars := make([]string, 0, len(k))
	for _, c := range k {
		chars = append(chars, regexp.QuoteMeta(string(c)))
	}
	return strings.Join(chars, keySeparatorClass)
}

// digits returns the decimal digits of s, in order.
func digits(s string) string {
	return strings.Map(func(c rune) rune {
		if '0' <= c && c <= '9' {
			return c
		}
		return -1
	}, s)
}

// scpPathWindow is how many bytes after a colon findEmail reads to find the "/" of an scp path.
const scpPathWindow = 256

// findEmail returns s[start:end], a match of the email pattern, as the span to redact. It returns
// none when "://" precedes the match, the user of a URL, and when a colon follows it and either the
// local part is exactly "git", the service account of an SSH remote, or the bytes after the colon
// are the start of an scp path: a "/" reached within [scpPathWindow] bytes with only the bytes
// [A-Za-z0-9._~-] before it, as in "deploy@host.example.com:/srv/app", "deploy@host.example.com:org/repo.git" and
// "deploy@host.example.com:~/x". Every other colon ends a sentence or a field and the address is redacted. The
// look-ahead is bounded, so a line of many matches is read in linear time.
func findEmail(s string, start, end int) ([][2]int, int) {
	if strings.HasSuffix(s[:start], "://") {
		return nil, end
	}
	if end < len(s) && s[end] == ':' {
		if s[start:strings.IndexByte(s[start:end], '@')+start] == "git" {
			return nil, end
		}
		rest := s[end+1:]
		rest = rest[:min(len(rest), scpPathWindow)]
		for i := 0; i < len(rest); i++ {
			c := rest[i]
			if c == '/' {
				return nil, end
			}
			if !isDigit(c) && !isLetter(c) && !strings.ContainsRune("._~-", rune(c)) {
				break
			}
		}
	}
	return [][2]int{{start, end}}, end
}

// isLetter reports whether c is an ASCII letter.
func isLetter(c byte) bool { return 'A' <= c&^0x20 && c&^0x20 <= 'Z' }

// validSSN reports whether m, of the form ddd-dd-dddd, has an area, a group and a serial the SSA
// issues: an area other than 000, 666 and 900 to 999, a group other than 00 and a serial other
// than 0000.
func validSSN(m string) bool {
	area, group, serial := m[:3], m[4:6], m[7:]
	return area != "000" && area != "666" && area[0] != '9' && group != "00" && serial != "0000"
}

// validCard reports whether m, digits with single spaces or dashes between them, is a card number:
// 13 to 19 digits, the prefix of a card issuer and a valid Luhn check digit. The issuer prefix
// keeps a millisecond timestamp, which starts with 1, and a compact date of this century, which
// starts with 20, from passing on their check digit alone. It reads m in place and allocates
// nothing, as a run of digit groups is checked once for every window in it.
func validCard(m string) bool {
	n, sum, p4 := 0, 0, 0
	for i := len(m) - 1; i >= 0; i-- {
		if !isDigit(m[i]) {
			continue
		}
		d := int(m[i] - '0')
		if n%2 == 1 {
			d *= 2
			if d >= 10 {
				d -= 9
			}
		}
		sum += d
		n++
	}
	if n < 13 || n > 19 || sum%10 != 0 {
		return false
	}
	for i, k := 0, 0; k < 4; i++ {
		if isDigit(m[i]) {
			p4 = p4*10 + int(m[i]-'0')
			k++
		}
	}
	return cardIssuer(p4)
}

// findCards returns the card numbers, by [validCard], in the run of digit groups that holds
// s[start:end], a match of the card pattern, and the end of that run. The run is the match widened
// over every digit group joined to it by a single space or dash, a group next to a word character
// aside. A run that is not a card number whole may hold one beside other digits, such as a card
// number and its security code, so its windows are tried: each span of 13 to 19 digits that starts
// at the start of a group and ends at the end of a group, or that lies inside one group of at most
// 19 digits and starts at its start or ends at its end. Every group start is tried, with at most
// seven windows each, so the work is linear in the length of the run.
//
// The spans returned are the union of the valid windows: windows that overlap merge into one span,
// so every digit of every valid window is redacted, and a window that passes by chance beside a
// card number never leaves part of the card in clear. The spans do not overlap and are in order.
//
// The digits left in clear hold no valid window under the boundaries that exist after redaction,
// where the edge of every span is the end of a group, so redacting the output again finds nothing
// more. A span that ends inside a group leaves the rest of that group as a group of its own, whose
// windows from the span's edge are tried by [closeSpans].
func findCards(s string, start, end int) ([][2]int, int) {
	start, end = digitRun(s, start, end)
	var out [][2]int
	// add merges a valid window into the last span when they overlap; windows come in order of
	// their start.
	add := func(a, b int) {
		if !validCard(s[a:b]) {
			return
		}
		if n := len(out); n > 0 && a < out[n-1][1] { // [lydite:exclude_from_mutation][windows are a group apart or overlap, so none starts where the last span ends]
			out[n-1][1] = max(out[n-1][1], b)
			return
		}
		out = append(out, [2]int{a, b})
	}
	for gs := start; gs < end; { // [lydite:exclude_from_mutation][a group that starts at end is empty and holds no window]
		ge := gs
		for ge < end && isDigit(s[ge]) {
			ge++
		}
		short := ge-gs <= 19
		for n := 13; short && n < ge-gs; n++ { // [lydite:exclude_from_mutation][the window of the whole group is added by the next loop, which reaches the same end]
			add(gs, gs+n)
		}
		for b, n := gs, 0; b < end && n <= 19; b++ { // [lydite:exclude_from_mutation][the extra iteration reaches 20 digits, past the window bound]
			if isSeparator(s[b]) {
				continue
			}
			n++
			if (b+1 == end || isSeparator(s[b+1])) && n >= 13 && n <= 19 {
				add(gs, b+1)
			}
		}
		for n := ge - gs - 1; short && n >= 13; n-- {
			add(ge-n, ge)
		}
		gs = ge + 1
	}
	return closeSpans(s, start, end, out), end
}

// closeSpans returns spans, the valid windows found in the run s[start:end], widened until the
// digits between them hold no valid window once every span edge is a group boundary. A window the
// run's own groups did not hold has an endpoint at a span edge that cuts a group, so only the
// windows from each such edge are tried, and a valid one is adjacent to the span and joins it.
// Every widening covers at least 13 digits no span held, so the work stays linear in the length of
// the run. Spans that come to touch merge into one.
func closeSpans(s string, start, end int, spans [][2]int) [][2]int {
	var out [][2]int
	for i := 0; i < len(spans); i++ {
		cur := spans[i]
		for changed := true; changed; {
			changed = false
			lo := start
			if n := len(out); n > 0 {
				lo = out[n-1][1]
			}
			if a := widenLeft(s, lo, cur[0]); a < cur[0] {
				cur[0], changed = a, true
				if n := len(out); n > 0 && a == out[n-1][1] {
					cur[0], out = out[n-1][0], out[:n-1]
				}
			}
			hi := end
			if i+1 < len(spans) {
				hi = spans[i+1][0]
			}
			if b := widenRight(s, cur[1], hi); b > cur[1] {
				cur[1], changed = b, true
				if i+1 < len(spans) && b == spans[i+1][0] {
					i++
					cur[1] = spans[i][1]
				}
			}
		}
		out = append(out, cur)
	}
	return out
}

// widenLeft returns the start of the longest valid window in s[lo:e] that ends at e, a span edge
// that cuts a group, or e when there is none. The window starts at the start of a group, lo
// included, or inside the group that ends at e when it holds at most 19 digits.
func widenLeft(s string, lo, e int) int {
	if e <= lo || !isDigit(s[e-1]) {
		return e
	}
	gs := e
	for gs > lo && isDigit(s[gs-1]) {
		gs--
	}
	short, best := e-gs <= 19, e
	for p, n := e-1, 0; p >= lo && n < 19; p-- { // [lydite:exclude_from_mutation][validCard refuses the 20-digit window the extra iteration reaches]
		if isSeparator(s[p]) {
			continue
		}
		n++
		groupStart := p == lo || isSeparator(s[p-1])
		if n >= 13 && (groupStart || short && p >= gs) && validCard(s[p:e]) { // [lydite:exclude_from_mutation][a group start is a groupStart: the byte before it is a separator or lo]
			best = p
		}
	}
	return best
}

// widenRight returns the end of the longest valid window in s[e:hi] that starts at e, a span edge
// that cuts a group, or e when there is none. The window ends at the end of a group, hi included,
// or inside the group that starts at e when it holds at most 19 digits.
func widenRight(s string, e, hi int) int {
	if e >= hi || !isDigit(s[e]) {
		return e
	}
	ge := e
	for ge < hi && isDigit(s[ge]) {
		ge++
	}
	short, best := ge-e <= 19, e
	for p, n := e, 0; p < hi && n < 19; p++ { // [lydite:exclude_from_mutation][validCard refuses the 20-digit window the extra iteration reaches]
		if isSeparator(s[p]) {
			continue
		}
		n++
		groupEnd := p+1 == hi || isSeparator(s[p+1])
		if n >= 13 && (groupEnd || short && p < ge) && validCard(s[e:p+1]) { // [lydite:exclude_from_mutation][s[ge] is a separator inside the run, which the loop skips]
			best = p + 1
		}
	}
	return best
}

// digitRun returns s[start:end], digit groups with single spaces or dashes between them, widened
// over every digit group joined to either end by a single space or dash. A group that touches a
// word character on its far side is not joined, as the card pattern does not match it there.
func digitRun(s string, start, end int) (int, int) {
	for start >= 2 && isSeparator(s[start-1]) && isDigit(s[start-2]) {
		j := start - 2
		for j > 0 && isDigit(s[j-1]) {
			j--
		}
		if j > 0 && isWordByte(s[j-1]) {
			break
		}
		start = j
	}
	for end+1 < len(s) && isSeparator(s[end]) && isDigit(s[end+1]) {
		j := end + 1
		for j < len(s) && isDigit(s[j]) {
			j++
		}
		if j < len(s) && isWordByte(s[j]) {
			break
		}
		end = j
	}
	return start, end
}

// isSeparator reports whether c separates the digit groups of a card number.
func isSeparator(c byte) bool { return c == ' ' || c == '-' }

// isDigit reports whether c is a decimal digit.
func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// isWordByte reports whether c is a word character, as \b in a regular expression reads it.
func isWordByte(c byte) bool {
	return isDigit(c) || 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || c == '_'
}

// cardIssuer reports whether p4, the first four digits of a number, starts with the prefix of a
// card issuer: Visa, Mastercard, American Express, Discover, UnionPay, JCB or Diners Club.
func cardIssuer(p4 int) bool {
	p2, p3 := p4/100, p4/10
	switch {
	case p4/1000 == 4:
		return true
	case 51 <= p2 && p2 <= 55, 2221 <= p4 && p4 <= 2720:
		return true
	case p2 == 34, p2 == 37:
		return true
	case p4 == 6011, p2 == 65, 644 <= p3 && p3 <= 649, p2 == 62:
		return true
	case 3528 <= p4 && p4 <= 3589:
		return true
	case p2 == 36, p2 == 38, 300 <= p3 && p3 <= 305:
		return true
	default:
		return false
	}
}

// validIBAN reports whether m, an IBAN that may hold spaces, is 15 to 34 characters long without
// them and has a valid ISO 13616 mod-97 checksum.
func validIBAN(m string) bool {
	s := strings.ReplaceAll(m, " ", "")
	if len(s) < 15 || len(s) > 34 {
		return false
	}
	rem := 0
	for _, c := range s[4:] + s[:4] {
		switch {
		case '0' <= c && c <= '9':
			rem = (rem*10 + int(c-'0')) % 97
		case 'A' <= c && c <= 'Z':
			rem = (rem*100 + int(c-'A'+10)) % 97
		default:
			return false
		}
	}
	return rem == 1
}
