package conversational

import (
	"slices"
	"strconv"
	"strings"
)

// Settings is a parsed settings string, the way a caller hands an adapter its options.
//
// The grammar is `key=value;key=value`. Spaces around a key and around a value are trimmed, the value is
// everything after the first `=` (so it may hold further `=`), and an empty value (`k=`) is the empty
// string. Empty segments, such as the one a trailing `;` leaves, are ignored; the empty string is the empty
// Settings. A duplicate key, a segment with no `=` and an empty key are errors. A value has no escape for
// `;`, so text after a `;` inside a value is read as another segment.
//
// The grammar holds no secret and an adapter never takes an API key from it: credentials reach an adapter
// by its own options. Errors name keys, or the position of a segment with no `=` (counting non-empty
// segments only), and never values. Because a `;` inside a value starts a new segment, the text after it can
// be read as a key and named in an error, so a settings string that holds a secret must not be logged.
//
// A Settings is not safe for concurrent use.
type Settings struct {
	values map[string]string
	taken  map[string]bool
}

// ParseSettings parses s. The error is an *Error of Kind InvalidRequest.
func ParseSettings(s string) (*Settings, error) {
	st := &Settings{values: map[string]string{}, taken: map[string]bool{}}
	n := 0
	for seg := range strings.SplitSeq(s, ";") {
		if strings.TrimSpace(seg) == "" {
			continue
		}
		n++
		key, value, ok := strings.Cut(seg, "=")
		key = strings.TrimSpace(key)
		switch {
		case !ok:
			return nil, settingsError("settings: segment " + strconv.Itoa(n) + " has no '='")
		case key == "":
			return nil, settingsError("settings: a value has no key")
		}
		if _, dup := st.values[key]; dup {
			return nil, settingsError("settings: duplicate key " + quote(key))
		}
		st.values[key] = strings.TrimSpace(value)
	}
	return st, nil
}

// Take returns the value of key and marks the key taken. It reports false when the key is absent.
func (s *Settings) Take(key string) (value string, ok bool) {
	value, ok = s.values[key]
	if ok {
		s.taken[key] = true
	}
	return value, ok
}

// Unused returns an error naming every key nobody has taken, sorted, or nil when there is none. An adapter
// calls it after taking the keys it understands, so a misspelt key fails instead of being ignored.
func (s *Settings) Unused() error {
	var keys []string
	for k := range s.values {
		if !s.taken[k] {
			keys = append(keys, quote(k))
		}
	}
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	return settingsError("settings: unknown keys " + strings.Join(keys, ", "))
}

func settingsError(msg string) error {
	return &Error{Kind: InvalidRequest, Err: invalidError(msg)}
}

func quote(key string) string { return `"` + key + `"` }
