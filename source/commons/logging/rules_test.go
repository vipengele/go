package logging

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// assertLine checks that r redacts in to want, read by its shape, that redacting want again
// changes nothing, and that a JSON line stays JSON.
func assertLine(t *testing.T, r *redactor, in, want string) {
	t.Helper()
	got := r.line(in)
	if got != want {
		t.Errorf("line(%q) = %q, want %q", in, got, want)
	}
	if again := r.line(got); again != got {
		t.Errorf("line(%q) = %q, want it unchanged", got, again)
	}
	if json.Valid([]byte(in)) && !json.Valid([]byte(got)) {
		t.Errorf("line(%q) = %q, not valid JSON", in, got)
	}
}

func TestRedactionMethodsDoNotChangeTheReceiver(t *testing.T) {
	base := NewRedaction().Keys("tenant").Prefixes("ghp_")
	withHTTP := base.HTTP().Keys("x-api-key")
	withIdentity := base.Identity().Prefixes("sk-")

	plain := newRedactor(base)
	for _, in := range []string{"Authorization: x", "x-api-key: k", "ssn: 1", "use sk-abc"} {
		if got := plain.line(in); got != in {
			t.Errorf("base: line(%q) = %q, want it unchanged", in, got)
		}
	}
	assertLine(t, plain, "tenant: acme", "tenant: [REDACTED]")
	assertLine(t, newRedactor(withHTTP), "use sk-abc", "use sk-abc")
	assertLine(t, newRedactor(withHTTP), "x-api-key: k", "x-api-key: [REDACTED]")
	assertLine(t, newRedactor(withIdentity), "x-api-key: k", "x-api-key: k")
	assertLine(t, newRedactor(withIdentity), "use sk-abc", "use sk-[REDACTED]")
}

func TestRedactionMethodsShareNoBackingArray(t *testing.T) {
	base := NewRedaction().Keys("a", "b")
	// Two extensions of one base write past its length; neither sees the other's key.
	one := base.Keys("one")
	two := base.Keys("two")
	if got := newRedactor(one).line("two: x"); got != "two: x" {
		t.Errorf("one redacts the key of two: %q", got)
	}
	if got := newRedactor(two).line("one: x"); got != "one: x" {
		t.Errorf("two redacts the key of one: %q", got)
	}
}

func TestRedactionIsOrderIndependentAndIdempotent(t *testing.T) {
	ssn := regexp.MustCompile(`EMP-\d{4}`)
	a := NewRedaction().HTTP().Payment().Keys("tenant").Prefixes("ghp_").Pattern("employee", ssn, nil)
	b := NewRedaction().Pattern("employee", ssn, nil).Prefixes("ghp_").Keys("tenant").Payment().HTTP().
		HTTP().Payment().Keys("tenant").Prefixes("ghp_")
	ra, rb := newRedactor(a), newRedactor(b)
	for _, in := range []string{
		"Authorization: x",
		"tenant: acme",
		"use ghp_abc and Bearer t",
		"card 4111 1111 1111 1111 for EMP-1234",
		`{"cvv":123,"iban":"x","msg":"pay DE89370400440532013000"}`,
	} {
		if ga, gb := ra.line(in), rb.line(in); ga != gb {
			t.Errorf("line(%q) = %q and %q in two orders", in, ga, gb)
		}
	}
}

func TestRedactionWithMergesEveryRule(t *testing.T) {
	employee := regexp.MustCompile(`EMP-\d{4}`)
	a := NewRedaction().HTTP().Keys("tenant")
	b := NewRedaction().Payment().Prefixes("ghp_").Pattern("employee", employee, nil)
	lines := map[string]string{
		"Authorization: x":       "Authorization: [REDACTED:credential]",
		"tenant: acme":           "tenant: [REDACTED]",
		"use ghp_abc":            "use ghp_[REDACTED]",
		"card 4111111111111111":  "card [REDACTED:card]",
		"by EMP-1234":            "by [REDACTED:employee]",
		"ssn 123-45-6789 stays":  "ssn 123-45-6789 stays",
		`{"cvv":123,"tenant":1}`: `{"cvv":"[REDACTED:cvv]","tenant":"[REDACTED]"}`,
	}
	ab, ba := newRedactor(a.With(b)), newRedactor(b.With(a))
	twice := newRedactor(a.With(b).With(b).With(a).With(a.With(b)))
	for in, want := range lines {
		assertLine(t, ab, in, want)
		assertLine(t, ba, in, want)
		assertLine(t, twice, in, want)
	}
}

func TestRedactionWithDoesNotChangeEitherSide(t *testing.T) {
	a := NewRedaction().Keys("a1", "a2")
	b := NewRedaction().Keys("b1", "b2").Identity()
	_ = a.With(b).Keys("extra")
	_ = b.With(a).Keys("other")
	ra, rb := newRedactor(a), newRedactor(b)
	for _, in := range []string{"b1: x", "extra: x", "ssn: 1", "other: x"} {
		if got := ra.line(in); got != in {
			t.Errorf("a: line(%q) = %q, want it unchanged", in, got)
		}
	}
	for _, in := range []string{"a1: x", "extra: x", "other: x"} {
		if got := rb.line(in); got != in {
			t.Errorf("b: line(%q) = %q, want it unchanged", in, got)
		}
	}
	// Two merges onto one base write past its length; neither sees the other's key.
	one := a.With(NewRedaction().Keys("one"))
	two := a.With(NewRedaction().Keys("two"))
	if got := newRedactor(one).line("two: x"); got != "two: x" {
		t.Errorf("one redacts the key of two: %q", got)
	}
	if got := newRedactor(two).line("one: x"); got != "one: x" {
		t.Errorf("two redacts the key of one: %q", got)
	}
}

func TestRedactionKeysMatchNormalised(t *testing.T) {
	tests := []struct {
		name  string
		red   Redaction
		keys  []string
		tag   string
		other []string
	}{
		{"http", NewRedaction().HTTP(), []string{"Authorization", "proxy_authorization", "setCookie", "SET COOKIE"}, "credential", []string{"X-Authorization", "auth"}},
		{"ssn", NewRedaction().Identity(), []string{"ssn", "SSN", "social_security_number", "socialSecurityNumber"}, "ssn", []string{"ssn2"}},
		{"dob", NewRedaction().Identity(), []string{"date_of_birth", "dateOfBirth", "Date-Of-Birth", "DOB", "birthDate"}, "dob", []string{"birth"}},
		{"phone", NewRedaction().Identity(), []string{"phone", "phoneNumber", "MOBILE", "telephone", "home_phone", "cellNumber"}, "phone", []string{"phones"}},
		{"email", NewRedaction().Identity(), []string{"email", "EmailAddress", "e-mail"}, "email", []string{"emails"}},
		{"address", NewRedaction().Identity(), []string{"address", "street_address", "postalCode", "ZIP", "shipping_address", "homeAddress", "zipCode"}, "address", []string{"ip"}},
		{"passport", NewRedaction().Identity(), []string{"passport", "passport-number"}, "passport", nil},
		{"licence", NewRedaction().Identity(), []string{"driver's licence", "driver_license", "drivers_licence", "DriversLicense"}, "licence", []string{"licence"}},
		{"national id", NewRedaction().Identity(), []string{"national_id", "nationalId"}, "national-id", nil},
		{"tax id", NewRedaction().Identity(), []string{"tax_id", "TaxID"}, "tax-id", nil},
		{"patient", NewRedaction().Health(), []string{"patient", "patientName", "PATIENT_NAME"}, "patient", nil},
		{"mrn", NewRedaction().Health(), []string{"mrn", "medicalRecordNumber"}, "mrn", nil},
		{"diagnosis", NewRedaction().Health(), []string{"diagnosis", "Diagnosis"}, "diagnosis", nil},
		{"insurance", NewRedaction().Health(), []string{"insurance_id", "memberId", "policy-number"}, "insurance", nil},
		{"service date", NewRedaction().Health(), []string{"date_of_service", "dateOfService"}, "service-date", nil},
		{"card", NewRedaction().Payment(), []string{"card_number", "cardNumber", "PAN", "credit-card"}, "card", []string{"card", "span"}},
		{"cvv", NewRedaction().Payment(), []string{"cvv", "CVC", "security_code"}, "cvv", nil},
		{"expiry", NewRedaction().Payment(), []string{"expiry", "Expiry"}, "expiry", nil},
		{"iban", NewRedaction().Payment(), []string{"iban", "IBAN"}, "iban", nil},
		{"account", NewRedaction().Payment(), []string{"accountNumber", "routing_number"}, "account", []string{"account"}},
		{"balance", NewRedaction().Payment(), []string{"balance", "BALANCE"}, "balance", nil},
		{"custom", NewRedaction().Keys("X-Api-Key"), []string{"x_api_key", "xApiKey", "X API KEY"}, "", []string{"api_key"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRedactor(tt.red)
			want := marker(tt.tag)
			for _, key := range tt.keys {
				if mk, ok := r.keyMarker(key); !ok || mk != want {
					t.Errorf("keyMarker(%q) = %q, %v, want %q, true", key, mk, ok, want)
				}
				assertLine(t, r, key+": secret value", key+": "+want)
				assertLine(t, r, `{"`+key+`":"secret","n":1}`, `{"`+key+`":"`+want+`","n":1}`)
				assertLine(t, r, `{"`+key+`":[1,2],"n":1}`, `{"`+key+`":"`+want+`","n":1}`)
			}
			for _, key := range tt.other {
				if _, ok := r.keyMarker(key); ok {
					t.Errorf("keyMarker(%q) reports a key, want none", key)
				}
				assertLine(t, r, key+": v", key+": v")
			}
		})
	}
}

func TestRedactionKeyOfASetAndOfKeysTakesTheSetMarker(t *testing.T) {
	for _, red := range []Redaction{NewRedaction().Keys("cookie").HTTP(), NewRedaction().HTTP().Keys("cookie")} {
		assertLine(t, newRedactor(red), "cookie: x", "cookie: [REDACTED:credential]")
	}
}

func TestRedactionLongerKeyIsTriedFirst(t *testing.T) {
	r := newRedactor(NewRedaction().Identity().Health())
	assertLine(t, r, "email address: a b", "email address: [REDACTED:email]")
	assertLine(t, r, "patient name: Ann Lee", "patient name: [REDACTED:patient]")
	assertLine(t, r, "phone number: 555 0100", "phone number: [REDACTED:phone]")
}

func TestRedactionIdentityLeavesDiagnosticsInFreeText(t *testing.T) {
	r := newRedactor(NewRedaction().HTTP().Identity())
	tests := []struct{ name, in, want string }{
		{"ssh refusal", "git@github.com: Permission denied (publickey).", "git@github.com: Permission denied (publickey)."},
		{"scp remote", "fetch git@github.com:org/repo.git failed", "fetch git@github.com:org/repo.git failed"},
		{"url user", "clone ssh://git@github.com/org/repo", "clone ssh://git@github.com/org/repo"},
		{"scp remote with a path", "pull deploy@host.example.com:/srv/app", "pull deploy@host.example.com:/srv/app"},
		{"git scp remote", "clone git@github.com:org/repo.git", "clone git@github.com:org/repo.git"},
		{"scp remote of a user", "pull deploy@host.example.com:org/repo.git", "pull deploy@host.example.com:org/repo.git"},
		{"scp remote of the home directory", "copy deploy@host.example.com:~/x", "copy deploy@host.example.com:~/x"},
		{"undotted host is no address", "copy u@h:~/x", "copy u@h:~/x"},
		{"first path segment of 255 bytes", "deploy@host.example.com:" + strings.Repeat("a", 255) + "/x", "deploy@host.example.com:" + strings.Repeat("a", 255) + "/x"},
		{"first path segment of 256 bytes", "deploy@host.example.com:" + strings.Repeat("a", 256) + "/x", "[REDACTED:email]:" + strings.Repeat("a", 256) + "/x"},
		{"address before a field with a later path", "recipients=alice@corp.com:primary;path=/inbox", "recipients=[REDACTED:email]:primary;path=/inbox"},
		{"address before a list with a later path", "alice@corp.com:admin,/home/alice", "[REDACTED:email]:admin,/home/alice"},
		{"scp target with no slash", "deploy@host.example.com:file.txt", "[REDACTED:email]:file.txt"},
		{"address before a colon and a space", "delivery failed for alice@corp.example: mailbox full", "delivery failed for [REDACTED:email]: mailbox full"},
		{"address before a colon and a value", "alice@corp.com:hunter2", "[REDACTED:email]:hunter2"},
		{"address before a colon and a sentence", "alice@corp.com: password reset requested", "[REDACTED:email]: password reset requested"},
		{"word key after a word", "server listen address: 0.0.0.0:8080", "server listen address: 0.0.0.0:8080"},
		{"word key after an initialism", "IP address: 10.0.0.1", "IP address: 10.0.0.1"},
		{"unlisted qualifier after a word", "Recipient address: 1 Main St", "Recipient address: 1 Main St"},
		{"json string with a word key after a word", `{"msg":"IP address: 10.0.0.1"}`, `{"msg":"IP address: 10.0.0.1"}`},
		{"email in prose", "contact bob@example.org today", "contact [REDACTED:email] today"},
		{"email in a url path", "see https://example.org/u/bob@example.org", "see https://example.org/u/[REDACTED:email]"},
		{"email in a json string", `{"msg":"from bob@example.org"}`, `{"msg":"from [REDACTED:email]"}`},
		{"qualified phone after a word", "home phone: 555 0100", "home phone: [REDACTED:phone]"},
		{"qualified address after a word", "Shipping address: 1 Main St", "Shipping address: [REDACTED:address]"},
		{"qualified phone, capitalised", "Customer phone: 555 0100", "Customer phone: [REDACTED:phone]"},
		{"zip code", "zip code: 90210", "zip code: [REDACTED:address]"},
		{"word key at the start", "Address: 1 Main St", "Address: [REDACTED:address]"},
		{"indented word key", "  zip: 90210", "  zip: [REDACTED:address]"},
		{"word key after a delimiter", "name: Ann, address: 1 Main St", "name: Ann, address: [REDACTED:address]"},
		{"word key after a delimiter and spaces", "user=ann;  mobile: 555 0100", "user=ann;  mobile: [REDACTED:phone]"},
		{"quoted word key", `body {"address": "1 Main St"}`, `body {"address": [REDACTED:address]`},
		{"json object key", `{"address":"1 Main St"}`, `{"address":"[REDACTED:address]"}`},
		{"json word key after an escape", `{"msg":"a\naddress: 1 Main St"}`, `{"msg":"a\naddress: [REDACTED:address]"}`},
		{"word key after a line break", "shipping details\naddress: 1 Main St", "shipping details\naddress: [REDACTED:address]"},
		{"word keys on consecutive lines", "name: Ann\r\nphone: 555 0100", "name: Ann\r\nphone: [REDACTED:phone]"},
		{"word key after a word on the next line", "ok\nIP address: 10.0.0.1", "ok\nIP address: 10.0.0.1"},
		{"key that is not a word after a word", "her date of birth: 1990-01-01", "her date of birth: [REDACTED:dob]"},
		{"longer key ending in a word", "email address: a@b", "email address: [REDACTED:email]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { assertLine(t, r, tt.in, tt.want) })
	}
}

func TestRedactionIdentityRedactsAWordKeyAfterALineBreakInAStringAttribute(t *testing.T) {
	_, rec := logJSON(t, NewRedaction().Identity(), func(l *slog.Logger) {
		l.Info("m", "v", "shipping details\naddress: 1 Main St", "w", "ok\nIP address: 10.0.0.1")
	})
	if rec["v"] != "shipping details\naddress: [REDACTED:address]" || rec["w"] != "ok\nIP address: 10.0.0.1" {
		t.Errorf("v = %q, w = %q", rec["v"], rec["w"])
	}
}

func TestRedactionValuePatterns(t *testing.T) {
	r := newRedactor(NewRedaction().Identity().Payment())
	tests := []struct{ name, in, want string }{
		{"ssn", "id 123-45-6789 ok", "id [REDACTED:ssn] ok"},
		{"ssn area 000", "id 000-45-6789", "id 000-45-6789"},
		{"ssn area 666", "id 666-45-6789", "id 666-45-6789"},
		{"ssn area 9xx", "id 912-45-6789", "id 912-45-6789"},
		{"ssn group 00", "id 123-00-6789", "id 123-00-6789"},
		{"ssn serial 0000", "id 123-45-0000", "id 123-45-0000"},
		{"ssn inside a longer run", "v1123-45-67890", "v1123-45-67890"},
		{"email", "from alice.b+x@mail.example.co.uk now", "from [REDACTED:email] now"},
		{"not an email", "at user@localhost", "at user@localhost"},
		{"visa", "card 4111111111111111.", "card [REDACTED:card]."},
		{"visa with spaces", "card 4111 1111 1111 1111 end", "card [REDACTED:card] end"},
		{"mastercard with dashes", "card 5555-5555-5555-4444 end", "card [REDACTED:card] end"},
		{"amex", "card 378282246310005", "card [REDACTED:card]"},
		{"luhn failure", "card 4111111111111112", "card 4111111111111112"},
		{"card followed by its cvv", "charge card 4111 1111 1111 1111 123", "charge card [REDACTED:card] 123"},
		{"unbroken card followed by its cvv", "charge 4111111111111111 123", "charge [REDACTED:card] 123"},
		{"card after a digit group", "ref 12 4111111111111111", "ref 12 [REDACTED:card]"},
		{"card with dashes followed by its cvv", "card 5555-5555-5555-4444-123 x", "card [REDACTED:card]-123 x"},
		{"card past the 19 digits the pattern matches", "ref 10 20 4111 1111 1111 1111", "ref 10 20 [REDACTED:card]"},
		{"two cards in one run", "4111 1111 1111 1111 5555 5555 5555 4444", "[REDACTED:card] [REDACTED:card]"},
		{"card at the start of one group", "n 4111111111111111123", "n [REDACTED:card]123"},
		{"card at the end of one group", "n 1234111111111111111", "n 123[REDACTED:card]"},
		{"card at the start of a group beside a card", "4111 1111 1111 1111 4111111111111111123", "[REDACTED:card] [REDACTED:card]123"},
		{"card at the end of a group whose rest completes a card", "4111 1111 1111 94111111111111111", "[REDACTED:card]"},
		{"card at the start of a group after a digit group", "ref 12 4111111111111111123", "ref 12 [REDACTED:card]123"},
		{"19 digits in groups with no card", "order 1234 5678 9012 3456 789", "order 1234 5678 9012 3456 789"},
		{"19 digits with no card", "order 1234567890123456789", "order 1234567890123456789"},
		{"digit group after a word", "id a12 4111111111111112", "id a12 4111111111111112"},
		{"json string with a card and its cvv", `{"msg":"pay 4111 1111 1111 1111 123"}`, `{"msg":"pay [REDACTED:card] 123"}`},
		{"json number holding a card", `{"n":4111111111111111123,"m":1}`, `{"n":"[REDACTED:card]","m":1}`},
		{"order number", "order 1234567812345678", "order 1234567812345678"},
		{"millisecond timestamp", "at 1700000000000 ms", "at 1700000000000 ms"},
		{"compact timestamp", "at 20240115103000123", "at 20240115103000123"},
		{"too short", "n 411111111111", "n 411111111111"},
		{"digits inside a word", "id a4111111111111111b", "id a4111111111111111b"},
		{"iban", "pay GB82WEST12345698765432 now", "pay [REDACTED:iban] now"},
		{"iban grouped", "pay DE89 3704 0044 0532 0130 00 now", "pay [REDACTED:iban] now"},
		{"iban checksum failure", "pay GB82WEST12345698765433", "pay GB82WEST12345698765433"},
		{"uuid", "id 4111e111-1111-1111-1111-111111111111", "id 4111e111-1111-1111-1111-111111111111"},
		{"date", "on 2024-01-15", "on 2024-01-15"},
		{"phone is key only", "call 555-123-4567", "call 555-123-4567"},
		{"json string", `{"msg":"ssn 123-45-6789","n":1}`, `{"msg":"ssn [REDACTED:ssn]","n":1}`},
		{"json number", `{"v":4111111111111111,"n":[378282246310005]}`, `{"v":"[REDACTED:card]","n":["[REDACTED:card]"]}`},
		{"json escaped newline before an email", `{"msg":"a\nalice@example.com"}`, `{"msg":"a\n[REDACTED:email]"}`},
		{"json unicode escape before an email", `{"msg":"\u0001alice@example.com"}`, `{"msg":"\u0001[REDACTED:email]"}`},
		{"json escaped backslash before an email", `{"msg":"a\\alice@example.com"}`, `{"msg":"a\\[REDACTED:email]"}`},
		{"key and value", "ssn: 123-45-6789", "ssn: [REDACTED:ssn]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { assertLine(t, r, tt.in, tt.want) })
	}
}

func TestRedactionCardOverlappedByAValidWindow(t *testing.T) {
	r := newRedactor(NewRedaction().Payment())
	card := "4111 1111 1111 1111"
	if !validCard("48 4111 1111 1111") {
		t.Fatal("the window 48 4111 1111 1111 is not a valid card number")
	}
	assertLine(t, r, "48 "+card, "[REDACTED:card]")

	// lead is three groups whose window with the first group of the card is a valid card number.
	lead := ""
	for n := range 100 {
		if l := fmt.Sprintf("4000 0000 00%02d", n); validCard(l+" 4111") && !validCard(l) {
			lead = l
			break
		}
	}
	if lead == "" {
		t.Fatal("no lead groups form a valid window with the card")
	}
	assertLine(t, r, "ref "+lead+" "+card+" end", "ref [REDACTED:card] end")
	assertLine(t, r, `{"msg":"ref `+lead+" "+card+`"}`, `{"msg":"ref [REDACTED:card]"}`)
}

func TestRedactionCardAtTheStartOfAGroupWhoseRestCompletesACard(t *testing.T) {
	r := newRedactor(NewRedaction().Payment())
	card := "4111111111111111"
	// tail is three groups that, after the digit 4 left over beside the card, form a valid card
	// number of 13 digits, while no window of the run's own groups holds them.
	tail := ""
	for n := range 100 {
		if l := fmt.Sprintf("4111 1111 11%02d", n); validCard("4 "+l) && !validCard(card+"4") {
			tail = l
			break
		}
	}
	if tail == "" {
		t.Fatal("no tail groups form a valid window with the leftover digit")
	}
	assertLine(t, r, "n "+card+"4 "+tail+" end", "n [REDACTED:card] end")
}

// cardWindows returns every window of the run s[start:end] that findCards tries: 13 to 19 digits
// from the start of a group to the end of a group, or inside one group of at most 19 digits from
// its start or to its end.
func cardWindows(s string, start, end int) [][2]int {
	groupStart := func(i int) bool { return i == start || isSeparator(s[i-1]) }
	groupEnd := func(i int) bool { return i == end || isSeparator(s[i]) }
	var out [][2]int
	for a := start; a < end; a++ {
		if !isDigit(s[a]) {
			continue
		}
		gs, ge := a, a
		for gs > start && isDigit(s[gs-1]) {
			gs--
		}
		for ge < end && isDigit(s[ge]) {
			ge++
		}
		for b, n := a, 0; b < end && n < 19; b++ {
			if !isDigit(s[b]) {
				continue
			}
			n++
			inGroup := b < ge && ge-gs <= 19 && (groupStart(a) || groupEnd(b+1))
			if n >= 13 && (groupStart(a) && groupEnd(b+1) || inGroup) {
				out = append(out, [2]int{a, b + 1})
			}
		}
	}
	return out
}

// randomCardLine returns a line of words and runs of 1 to 19 digit groups, joined by a space or a
// dash, whose groups are often cut from valid card numbers so that runs hold valid windows.
func randomCardLine(rng *rand.Rand) string {
	cards := []string{"4111111111111111", "5555555555554444", "378282246310005", "4111111111111", "6011111111111117"}
	var b strings.Builder
	b.WriteString("ref")
	for range 1 + rng.IntN(4) {
		b.WriteString(" ")
		for g := range 1 + rng.IntN(8) {
			if g > 0 {
				b.WriteString([]string{" ", "-"}[rng.IntN(2)])
			}
			n := 1 + rng.IntN(19)
			if rng.IntN(2) == 0 {
				stream := strings.Repeat(cards[rng.IntN(len(cards))], 2)
				at := rng.IntN(len(stream) - n + 1)
				b.WriteString(stream[at : at+n])
				continue
			}
			for range n {
				b.WriteByte(byte('0' + rng.IntN(10)))
			}
		}
		b.WriteString([]string{" x", " pay", " end"}[rng.IntN(3)])
	}
	return b.String()
}

func TestRedactionRandomCardRunsAreIdempotentAndLeaveNoCard(t *testing.T) {
	red := NewRedaction().Payment()
	r := newRedactor(red)
	rng := rand.New(rand.NewPCG(397, 1))
	for range 2000 {
		in := randomCardLine(rng)
		covered := 0
		for _, m := range cardPattern.FindAllStringIndex(in, -1) {
			if m[0] < covered {
				continue
			}
			spans, runEnd := findCards(in, m[0], m[1])
			start, _ := digitRun(in, m[0], m[1])
			covered = runEnd
			for _, w := range cardWindows(in, start, runEnd) {
				if !validCard(in[w[0]:w[1]]) {
					continue
				}
				if !slices.ContainsFunc(spans, func(sp [2]int) bool { return sp[0] <= w[0] && w[1] <= sp[1] }) {
					t.Errorf("findCards(%q) = %v leaves the card %q in clear", in, spans, in[w[0]:w[1]])
				}
			}
		}

		once := r.line(in)
		if again := r.line(once); again != once {
			t.Errorf("line(%q) = %q, and again %q", in, once, again)
		}

		_, rec := logJSON(t, red, func(l *slog.Logger) { l.Info("m", "v", in) })
		v, _ := rec["v"].(string)
		if _, rec := logJSON(t, red, func(l *slog.Logger) { l.Info("m", "v", v) }); rec["v"] != v {
			t.Errorf("handler: %q redacts to %q, and again to %q", in, v, rec["v"])
		}

		var first, second bytes.Buffer
		writeAll(t, newRedactingWriter(&first, r), in+"\n")
		writeAll(t, newRedactingWriter(&second, r), first.String())
		if second.String() != first.String() {
			t.Errorf("writer: %q redacts to %q, and again to %q", in, first.String(), second.String())
		}
	}
}

// longDigitRun returns a run of n one-digit groups, which holds no card number.
func longDigitRun(n int) string { return "x " + strings.Repeat("1 ", n) }

// bestOf3 returns the shortest of three timed runs of f, which damps scheduler noise.
func bestOf3(f func()) time.Duration {
	best := time.Duration(1<<63 - 1)
	for range 3 {
		begin := time.Now()
		f()
		best = min(best, time.Since(begin))
	}
	return best
}

// requireLinear fails when f over 4n units takes more than 10 times as long as over n: a linear
// pass takes about 4 times as long and a quadratic one about 16. The smaller time is floored at
// 5ms so timer resolution does not decide the ratio, and 30s is a ceiling against a hang. The
// bound is a ratio, so it does not depend on how fast the machine is.
func requireLinear(t *testing.T, what string, n int, f func(n int)) {
	t.Helper()
	small := max(bestOf3(func() { f(n) }), 5*time.Millisecond)
	large := bestOf3(func() { f(4 * n) })
	if large > 30*time.Second || large > 10*small {
		t.Errorf("%s took %v over %d units and %v over %d: not linear", what, small, n, large, 4*n)
	}
}

func TestRedactionLongDigitRunTakesLinearTime(t *testing.T) {
	red := NewRedaction().Payment()
	run := longDigitRun(32000)

	out, _ := logJSON(t, red, func(l *slog.Logger) { l.Info("m", "v", run) })
	if !strings.Contains(out, run) {
		t.Error("the handler changed a run that holds no card number")
	}
	var buf bytes.Buffer
	writeAll(t, newRedactingWriter(&buf, newRedactor(red)), run+"\n")
	if buf.String() != run+"\n" {
		t.Error("the writer changed a run that holds no card number")
	}

	requireLinear(t, "the handler over a long digit run", 8000, func(n int) {
		v := longDigitRun(n)
		logJSON(t, red, func(l *slog.Logger) { l.Info("m", "v", v) })
	})
	requireLinear(t, "the writer over a long digit run", 8000, func(n int) {
		var b bytes.Buffer
		writeAll(t, newRedactingWriter(&b, newRedactor(red)), longDigitRun(n)+"\n")
	})
}

func TestRedactionRepeatedAddressBeforeColonTakesLinearTime(t *testing.T) {
	const unit = "a@b.co:"
	requireLinear(t, "findEmail over addresses before a colon", 40000, func(n int) {
		in := strings.Repeat(unit, n)
		for i := range n {
			start := i * len(unit)
			findEmail(in, start, start+len("a@b.co"))
		}
	})
}

func BenchmarkRedactionLongDigitRun(b *testing.B) {
	r, run := newRedactor(NewRedaction().Payment()), longDigitRun(32000)
	for b.Loop() {
		r.line(run)
	}
}

func TestRedactionMarkerIsNotRedactedAgain(t *testing.T) {
	anything := regexp.MustCompile(`[A-Za-z:]+`)
	r := newRedactor(NewRedaction().HTTP().Identity().Payment().Pattern("word", anything, nil))
	for _, in := range []string{"[REDACTED:ssn]", "[REDACTED]", "[REDACTED:card][REDACTED:credential]"} {
		if got := r.line(in); got != in {
			t.Errorf("line(%q) = %q, want it unchanged", in, got)
		}
	}
}

func TestRedactionCustomPattern(t *testing.T) {
	employee := regexp.MustCompile(`\bEMP-\d{4}\b`)
	even := func(m string) bool { return (m[len(m)-1]-'0')%2 == 0 }

	always := newRedactor(NewRedaction().Pattern("employee", employee, nil))
	assertLine(t, always, "by EMP-1234 and EMP-1235", "by [REDACTED:employee] and [REDACTED:employee]")
	assertLine(t, always, `{"by":"EMP-1235"}`, `{"by":"[REDACTED:employee]"}`)

	validated := newRedactor(NewRedaction().Pattern("employee", employee, even))
	assertLine(t, validated, "by EMP-1234 and EMP-1235", "by [REDACTED:employee] and EMP-1235")

	quoted := newRedactor(NewRedaction().Pattern("q", regexp.MustCompile(`x".*?"`), nil))
	assertLine(t, quoted, `{"a":"x","b":"y"}`, `{"a":"x","b":"y"}`)
	assertLine(t, quoted, `text x"y" end`, `text [REDACTED:q] end`)
}

func TestRedactionPatternRefusesAnInvalidName(t *testing.T) {
	for _, name := range []string{"", "Upper", "has space", `quo"te`, "brack]et", "-dash"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Pattern(%q) did not panic", name)
				}
			}()
			NewRedaction().Pattern(name, regexp.MustCompile(`x`), nil)
		}()
	}
	defer func() {
		if recover() == nil {
			t.Error("Pattern with a nil regexp did not panic")
		}
	}()
	NewRedaction().Pattern("ok", nil, nil)
}

func TestRedactionAttributes(t *testing.T) {
	red := NewRedaction().Identity().Payment().Health()
	out, rec := logJSON(t, red, func(l *slog.Logger) {
		l.Info("mail alice@example.com",
			"dateOfBirth", "1990-01-01",
			slog.Group("patient", "Patient_Name", "Ann Lee", "note", "card 4111 1111 1111 1111"),
			"balance", 12.5,
			"msg2", "iban GB82WEST12345698765432",
			"order", "1234567812345678",
		)
	})
	if rec["msg"] != "mail [REDACTED:email]" {
		t.Errorf("msg = %v", rec["msg"])
	}
	if rec["dateOfBirth"] != "[REDACTED:dob]" || rec["balance"] != "[REDACTED:balance]" {
		t.Errorf("record = %v", rec)
	}
	if rec["patient"] != "[REDACTED:patient]" {
		t.Errorf("patient = %v, want the group redacted under its key", rec["patient"])
	}
	if rec["msg2"] != "iban [REDACTED:iban]" || rec["order"] != "1234567812345678" {
		t.Errorf("record = %v", rec)
	}
	for _, secret := range []string{"alice", "1990", "Ann", "4111", "GB82"} {
		if strings.Contains(out, secret) {
			t.Errorf("output %q leaks %q", out, secret)
		}
	}
}

func TestRedactionAttributeGroupKeys(t *testing.T) {
	_, rec := logJSON(t, NewRedaction().Payment(), func(l *slog.Logger) {
		l.Info("m", slog.Group("pay", "CVV", 123, "note", "4111111111111111"), "v", struct{ IBAN string }{"x"})
	})
	pay, _ := rec["pay"].(map[string]any)
	if pay["CVV"] != "[REDACTED:cvv]" || pay["note"] != "[REDACTED:card]" {
		t.Errorf("pay = %v", pay)
	}
	v, _ := rec["v"].(map[string]any)
	if v["IBAN"] != "[REDACTED:iban]" {
		t.Errorf("v = %v", v)
	}
}

func TestRedactionTextHandler(t *testing.T) {
	var buf bytes.Buffer
	h := newRedactingHandler(slog.NewTextHandler(&buf, nil), newRedactor(NewRedaction().Identity()), FormatText)
	slog.New(h).Info("ssn 123-45-6789", "email_address", "a@b.co", "v", struct{ Mail string }{"bob@example.org"})
	out := buf.String()
	for _, want := range []string{`msg="ssn [REDACTED:ssn]"`, `email_address=[REDACTED:email]`, `v={Mail:[REDACTED:email]}`} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q lacks %q", out, want)
		}
	}
}

func TestRedactingWriterValuePatterns(t *testing.T) {
	red := NewRedaction().Identity().Payment()
	in := "card 4111 1111 1111 1111 for alice@example.com\n" +
		`{"msg":"ssn 123-45-6789","pan":4111111111111111,"n":4111111111111111}` + "\n"
	want := "card [REDACTED:card] for [REDACTED:email]\n" +
		`{"msg":"ssn [REDACTED:ssn]","pan":"[REDACTED:card]","n":"[REDACTED:card]"}` + "\n"
	for i := range len(in) + 1 {
		var out bytes.Buffer
		w := newRedactingWriter(&out, newRedactor(red))
		writeAll(t, w, in[:i], in[i:])
		if out.String() != want {
			t.Fatalf("split at %d: got %q, want %q", i, out.String(), want)
		}
	}
}

func TestRedactingWriterOverflowCardStraddlingCut(t *testing.T) {
	red := NewRedaction().Payment()
	card := "4111 1111 1111 1111"
	// The card starts just before where the overflow cut falls.
	line := filler(maxBuffered+1-overflowWindow-5) + " " + card + " " + filler(overflowWindow) + "\n"
	var out bytes.Buffer
	w := newRedactingWriter(&out, newRedactor(red))
	writeAll(t, w, line)
	if strings.Contains(out.String(), "1111") {
		t.Errorf("output leaks the card around the cut")
	}
	if !strings.Contains(out.String(), " [REDACTED:card] ") {
		t.Errorf("output lacks the marker")
	}
}

func TestRedactingWriterCardBesideDigitsSplitAtEveryOffset(t *testing.T) {
	r := newRedactor(NewRedaction().Payment())
	for _, line := range []string{
		"charge card 4111 1111 1111 1111 123",
		"charge 4111111111111111 123",
		"ref 12 4111111111111111",
		"card 5555-5555-5555-4444-123 x",
		"order 1234 5678 9012 3456 789",
		`{"msg":"pay 4111 1111 1111 1111 123","n":4111111111111111123}`,
	} {
		t.Run(line, func(t *testing.T) {
			t.Parallel()
			want := r.line(line) + "\n"
			if strings.Contains(want, "4111") || strings.Contains(want, "5555") {
				t.Fatalf("line redacted to %q", want)
			}
			in := line + "\n"
			for i := range len(in) + 1 {
				for j := i; j <= len(in); j++ {
					var out bytes.Buffer
					w := newRedactingWriter(&out, r)
					writeAll(t, w, in[:i], in[i:j], in[j:])
					if got := out.String(); got != want {
						t.Fatalf("split at %d,%d: got %q, want %q", i, j, got, want)
					}
				}
			}
		})
	}
}

func TestRedactingWriterOverflowCardBesideDigitsAtTheCut(t *testing.T) {
	r := newRedactor(NewRedaction().Payment())
	// Each cut is a count of the run's bytes before the overflow cut: the run's ends, the bytes
	// around each separator and the end of the card inside an unbroken run.
	tests := []struct {
		run  string
		cuts []int
	}{
		{"4111 1111 1111 1111 123", []int{-1, 0, 1, 10, 18, 19, 20, 21, 23, 24}},
		{"12 4111111111111111", []int{-1, 0, 1, 2, 3, 4, 10, 19, 20}},
		{"4111111111111111123", []int{-1, 0, 1, 15, 16, 17, 19, 20}},
	}
	for _, tt := range tests {
		t.Run(tt.run, func(t *testing.T) {
			t.Parallel()
			for _, k := range tt.cuts {
				// The run starts after maxBuffered+1 bytes, and the window an overflow retains,
				// the last overflowWindow bytes held, starts k bytes into it.
				head := filler(maxBuffered) + " " + tt.run + " " + filler(overflowWindow+k-1-len(tt.run))
				var out bytes.Buffer
				w := newRedactingWriter(&out, r)
				writeAll(t, w, head)
				if out.Len() == 0 {
					t.Fatalf("cut %d into the run: no overflow", k)
				}
				writeAll(t, w, " tail\n")
				got, want := out.String(), r.line(head+" tail")+"\n"
				if got != want {
					t.Fatalf("cut %d into the run: got suffix %q, want suffix %q", k, got[len(got)-300:], want[len(want)-300:])
				}
				if strings.Contains(got, "4111") {
					t.Fatalf("cut %d into the run: output leaks the card", k)
				}
			}
		})
	}
}

func TestRedactingWriterFlushInsideCard(t *testing.T) {
	var out bytes.Buffer
	w := newRedactingWriter(&out, newRedactor(NewRedaction().Payment()))
	writeAll(t, w, "card 4111111111111111")
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	writeAll(t, w, "999 tail\n")
	if got, want := out.String(), "card [REDACTED:card] tail\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRedactionConcurrentUse(t *testing.T) {
	base := NewRedaction().HTTP().Identity()
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			red := base.Keys(fmt.Sprintf("k%d", i)).Payment()
			var out syncBuf
			l, err := New(Options{Writer: &out, Format: FormatJSON, Redaction: red})
			if err != nil {
				t.Error(err)
				return
			}
			for range 20 {
				l.InfoContext(t.Context(), "ssn 123-45-6789", fmt.Sprintf("k%d", i), "v", "Authorization", "x")
			}
			if strings.Contains(out.String(), "123-45-6789") || strings.Contains(out.String(), `"v"`) {
				t.Errorf("output leaks: %s", out.String())
			}
		})
	}
	wg.Wait()
	if got := newRedactor(base).line("k3: v"); got != "k3: v" {
		t.Errorf("base gained a key: %q", got)
	}
}

// syncBuf is a bytes.Buffer safe for concurrent use.
type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestValidators(t *testing.T) {
	for _, d := range []string{"4111111111111111", "378282246310005", "5555555555554444", "6011111111111117", "3530111333300000", "2223003122003222"} {
		if !validCard(d) {
			t.Errorf("validCard(%q) = false", d)
		}
	}
	for _, d := range []string{"4111111111111112", "1700000000000", "9111111111111111", "411111111111", "41111111111111111111"} {
		if validCard(d) {
			t.Errorf("validCard(%q) = true", d)
		}
	}
	for _, s := range []string{"GB82WEST12345698765432", "DE89 3704 0044 0532 0130 00", "FR1420041010050500013M02606"} {
		if !validIBAN(s) {
			t.Errorf("validIBAN(%q) = false", s)
		}
	}
	for _, s := range []string{"GB82WEST12345698765433", "GB82", "GB82WEST1234569876543!"} {
		if validIBAN(s) {
			t.Errorf("validIBAN(%q) = true", s)
		}
	}
}
