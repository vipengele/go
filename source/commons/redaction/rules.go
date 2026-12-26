package redaction

import (
	"regexp"
	"strings"
)

// valueRule is a pattern Rule as the [Redactor] applies it: a match of re that validate accepts,
// or every match when validate is nil, becomes the marker of tag. A rule with find redacts, for a
// match s[start:end] of re, the spans find returns, and ignores validate; find also returns the
// end of the text it covered, and a later match of re that starts before that end is not passed to
// it again.
type valueRule struct {
	tag      string
	re       *regexp.Regexp
	validate func(string) bool
	find     func(s string, start, end int) (spans [][2]int, covered int)
}

// credentialTag is the tag of the HTTP rules.
const credentialTag = "credential"

// The value patterns of the Policies; each match is checked by its validator.
var (
	ssnPattern   = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	emailPattern = regexp.MustCompile(
		`\b[A-Za-z0-9][A-Za-z0-9._%+-]*@[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)*\.[A-Za-z]{2,}\b`)
	cardPattern = regexp.MustCompile(`\b\d(?:[ -]?\d){12,18}\b`)
	ibanPattern = regexp.MustCompile(`\b[A-Z]{2}\d{2}(?:[A-Z0-9]{11,30}|(?: [A-Z0-9]{4}){2,7}(?: [A-Z0-9]{1,3})?)\b`)
)

// nameRule returns the Rule of the field names with the marker of tag.
func nameRule(tag string, names ...string) Rule { return NewRule(Name(names...), Marker(tag)) }

// wordRule returns the Rule of the field names with the marker of tag, of which words are the
// ordinary words, which a "Name:" in text matches only after a delimiter, so a sentence that uses
// the word is not a key.
func wordRule(tag string, words []string, names ...string) Rule {
	return NewRule(Finder{kind: findName, names: names, words: words}, Marker(tag))
}

// httpName is the name of the Policy [Redaction.HTTP].
const httpName = "http"

// httpPolicy returns the Rules of [Redaction.HTTP]: the credential headers, then the
// authentication schemes, which match in any letter case.
func httpPolicy() []Rule {
	return policy(httpName,
		nameRule(credentialTag, "Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie"),
		NewRule(Finder{kind: findPrefix, prefixes: []string{"Bearer ", "Basic "}, fold: true}, Marker(credentialTag)),
	)
}

// identityPolicy returns the Rules of [Redaction.Identity]. The email pattern comes before the
// SSN pattern, so an address whose local part holds an SSN is redacted whole.
func identityPolicy() []Rule {
	return policy("identity",
		nameRule("ssn", "ssn", "social security number"),
		nameRule("dob", "date of birth", "dob", "birth date"),
		wordRule("phone", []string{"phone", "mobile", "telephone"},
			"phone", "phone number", "mobile", "telephone",
			"home phone", "work phone", "mobile phone", "cell phone", "customer phone", "contact phone",
			"mobile number", "cell number", "telephone number"),
		nameRule("email", "email", "email address"),
		wordRule("address", []string{"address", "zip"},
			"address", "street address", "postal code", "zip",
			"home address", "shipping address", "billing address", "mailing address", "postal address",
			"delivery address", "residential address", "customer address", "zip code", "postcode"),
		nameRule("passport", "passport", "passport number"),
		nameRule("licence", "driver's licence", "driver's license", "driver licence", "driver license"),
		nameRule("national-id", "national id"),
		nameRule("tax-id", "tax id"),
		NewRule(Finder{kind: findPattern, re: emailPattern, find: findEmail}, Marker("email")),
		NewRule(Pattern(ssnPattern, validSSN), Marker("ssn")),
	)
}

// healthPolicy returns the Rules of [Redaction.Health].
func healthPolicy() []Rule {
	return policy("health",
		nameRule("patient", "patient name", "patient"),
		nameRule("mrn", "mrn", "medical record number"),
		nameRule("diagnosis", "diagnosis"),
		nameRule("insurance", "insurance id", "member id", "policy number"),
		nameRule("service-date", "date of service"),
	)
}

// paymentPolicy returns the Rules of [Redaction.Payment]. The IBAN pattern comes before the card
// pattern, so the digit groups of an IBAN are not read as a card number.
func paymentPolicy() []Rule {
	return policy("payment",
		nameRule("card", "card number", "pan", "credit card"),
		nameRule("cvv", "cvv", "cvc", "security code"),
		nameRule("expiry", "expiry"),
		nameRule("iban", "iban"),
		nameRule("account", "account number", "routing number"),
		nameRule("balance", "balance"),
		NewRule(Pattern(ibanPattern, validIBAN), Marker("iban")),
		NewRule(Finder{kind: findPattern, re: cardPattern, find: findCards}, Marker("card")),
	)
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
