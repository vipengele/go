package jsonschema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// validate checks the JSON instance against the schema document, supporting
// exactly the keywords the emitter writes. It is a test file, since the
// project depends on the standard library only. Numbers are compared exactly,
// so a value one past a 64-bit bound fails.
func validate(schemaDoc, instance []byte) error {
	var doc map[string]any
	if err := decodeNumbers(schemaDoc, &doc); err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	var inst any
	if err := decodeNumbers(instance, &inst); err != nil {
		return fmt.Errorf("instance: %w", err)
	}
	defs, _ := doc["$defs"].(map[string]any)
	v := validator{defs: defs}
	return v.check(doc, inst, "$")
}

func decodeNumbers(data []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(into)
}

type validator struct {
	defs map[string]any
}

func (v validator) check(schema map[string]any, inst any, path string) error {
	for _, key := range sortedKeys(schema) {
		val := schema[key]
		var err error
		switch key {
		case "$schema", "$defs", "format", "contentEncoding":
		case "$ref":
			err = v.ref(val.(string), inst, path)
		case "type":
			err = checkType(val, inst, path)
		case "enum":
			err = checkEnum(val.([]any), inst, path)
		case "pattern":
			err = checkPattern(val.(string), inst, path)
		case "minimum", "maximum":
			err = checkBound(key, val.(json.Number), inst, path)
		case "items":
			err = v.checkItems(val.(map[string]any), inst, path)
		case "minItems", "maxItems":
			err = checkItemCount(key, val.(json.Number), inst, path)
		case "properties", "required", "propertyNames", "additionalProperties":
			err = v.checkObject(key, schema, inst, path)
		case "anyOf":
			err = v.anyOf(val.([]any), inst, path)
		default:
			err = fmt.Errorf("%s: keyword %q is not one the emitter writes", path, key)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func (v validator) ref(ref string, inst any, path string) error {
	name, ok := strings.CutPrefix(ref, "#/$defs/")
	if !ok {
		return fmt.Errorf("%s: $ref %q does not point into $defs", path, ref)
	}
	target, ok := v.defs[name].(map[string]any)
	if !ok {
		return fmt.Errorf("%s: $ref %q names no def", path, ref)
	}
	return v.check(target, inst, path)
}

func (v validator) anyOf(alts []any, inst any, path string) error {
	var reasons []string
	for _, alt := range alts {
		err := v.check(alt.(map[string]any), inst, path)
		if err == nil {
			return nil
		}
		reasons = append(reasons, err.Error())
	}
	return fmt.Errorf("%s: matches none of anyOf: %s", path, strings.Join(reasons, "; "))
}

func jsonTypes(inst any) []string {
	switch x := inst.(type) {
	case nil:
		return []string{"null"}
	case bool:
		return []string{"boolean"}
	case string:
		return []string{"string"}
	case json.Number:
		if r, ok := new(big.Rat).SetString(x.String()); ok && r.IsInt() {
			return []string{"number", "integer"}
		}
		return []string{"number"}
	case map[string]any:
		return []string{"object"}
	case []any:
		return []string{"array"}
	}
	return nil
}

func checkType(want any, inst any, path string) error {
	var allowed []string
	switch w := want.(type) {
	case string:
		allowed = []string{w}
	case []any:
		for _, e := range w {
			allowed = append(allowed, e.(string))
		}
	}
	for _, have := range jsonTypes(inst) {
		if slices.Contains(allowed, have) {
			return nil
		}
	}
	return fmt.Errorf("%s: type %v does not allow %v", path, allowed, jsonTypes(inst))
}

func checkEnum(allowed []any, inst any, path string) error {
	if slices.ContainsFunc(allowed, func(v any) bool { return reflect.DeepEqual(v, inst) }) {
		return nil
	}
	return fmt.Errorf("%s: %v is not one of %v", path, inst, allowed)
}

func checkPattern(pattern string, inst any, path string) error {
	s, ok := inst.(string)
	if !ok {
		return nil
	}
	if !regexp.MustCompile(pattern).MatchString(s) {
		return fmt.Errorf("%s: %q does not match %q", path, s, pattern)
	}
	return nil
}

func checkBound(keyword string, limit json.Number, inst any, path string) error {
	n, ok := inst.(json.Number)
	if !ok {
		return nil
	}
	value, _ := new(big.Rat).SetString(n.String())
	bound, _ := new(big.Rat).SetString(limit.String())
	cmp := value.Cmp(bound)
	if (keyword == "minimum" && cmp < 0) || (keyword == "maximum" && cmp > 0) {
		return fmt.Errorf("%s: %s violates %s %s", path, n, keyword, limit)
	}
	return nil
}

func (v validator) checkItems(items map[string]any, inst any, path string) error {
	arr, ok := inst.([]any)
	if !ok {
		return nil
	}
	for i, e := range arr {
		if err := v.check(items, e, fmt.Sprintf("%s[%d]", path, i)); err != nil {
			return err
		}
	}
	return nil
}

func checkItemCount(keyword string, limit json.Number, inst any, path string) error {
	arr, ok := inst.([]any)
	if !ok {
		return nil
	}
	n, _ := limit.Int64()
	if (keyword == "minItems" && int64(len(arr)) < n) || (keyword == "maxItems" && int64(len(arr)) > n) {
		return fmt.Errorf("%s: %d items violates %s %d", path, len(arr), keyword, n)
	}
	return nil
}

// checkObject applies properties, required, propertyNames and
// additionalProperties together, since additionalProperties depends on
// properties. It runs once per keyword, so each keyword's own result is
// reported.
func (v validator) checkObject(keyword string, schema map[string]any, inst any, path string) error {
	obj, ok := inst.(map[string]any)
	if !ok {
		return nil
	}
	props, _ := schema["properties"].(map[string]any)
	switch keyword {
	case "required":
		for _, name := range schema["required"].([]any) {
			if _, ok := obj[name.(string)]; !ok {
				return fmt.Errorf("%s: required key %q is missing", path, name)
			}
		}
	case "properties":
		for _, name := range sortedKeys(obj) {
			if sub, ok := props[name].(map[string]any); ok {
				if err := v.check(sub, obj[name], path+"."+name); err != nil {
					return err
				}
			}
		}
	case "propertyNames":
		names := schema["propertyNames"].(map[string]any)
		for _, name := range sortedKeys(obj) {
			if err := v.check(names, name, path+"{"+name+"}"); err != nil {
				return err
			}
		}
	case "additionalProperties":
		extra := schema["additionalProperties"].(map[string]any)
		for _, name := range sortedKeys(obj) {
			if _, declared := props[name]; declared {
				continue
			}
			if err := v.check(extra, obj[name], path+"."+name); err != nil {
				return err
			}
		}
	}
	return nil
}

func TestValidatorAccepts(t *testing.T) {
	schema := []byte(`{"$schema":"x","type":"object","properties":{"a":{"type":["string","null"]}},"required":["a"]}`)
	for _, inst := range []string{`{"a":"x"}`, `{"a":null}`, `{"a":"x","extra":1}`} {
		if err := validate(schema, []byte(inst)); err != nil {
			t.Errorf("%s: %v", inst, err)
		}
	}
}

func TestValidatorRejects(t *testing.T) {
	tests := []struct {
		name     string
		schema   string
		instance string
		want     string
	}{
		{"a wrong type", `{"type":"string"}`, `1`, "$:"},
		{"a missing required key", `{"type":"object","properties":{"a":{}},"required":["a"]}`, `{}`, `required key "a"`},
		{"an unexpected null", `{"type":"object","properties":{"a":{"type":"string"}}}`, `{"a":null}`, "$.a"},
		{"a null where anyOf lacks it", `{"anyOf":[{"type":"string"},{"type":"integer"}]}`, `null`, "anyOf"},
		{"one past the int64 maximum", `{"type":"integer","minimum":-9223372036854775808,"maximum":9223372036854775807}`, `9223372036854775808`, "maximum"},
		{"one past the int64 minimum", `{"type":"integer","minimum":-9223372036854775808,"maximum":9223372036854775807}`, `-9223372036854775809`, "minimum"},
		{"one past the uint64 maximum", `{"type":"integer","minimum":0,"maximum":18446744073709551615}`, `18446744073709551616`, "maximum"},
		{"below an unsigned minimum", `{"type":"integer","minimum":0}`, `-1`, "minimum"},
		{"a fraction where an integer is required", `{"type":"integer"}`, `1.5`, "$:"},
		{"a key failing propertyNames", `{"type":"object","propertyNames":{"pattern":"^[0-9]+$"},"additionalProperties":{}}`, `{"x":1}`, "does not match"},
		{"a value failing additionalProperties", `{"type":"object","additionalProperties":{"type":"integer"}}`, `{"k":"v"}`, "$.k"},
		{"too few items", `{"type":"array","minItems":2,"maxItems":2}`, `[1]`, "minItems"},
		{"too many items", `{"type":"array","minItems":2,"maxItems":2}`, `[1,2,3]`, "maxItems"},
		{"an item of the wrong type", `{"type":"array","items":{"type":"string"}}`, `["a",1]`, "$[1]"},
		{"a $ref to no def", `{"$ref":"#/$defs/Nope"}`, `1`, "names no def"},
		{"a string outside an enum", `{"type":"string","enum":["a","b"]}`, `"c"`, "is not one of"},
		{"the empty string outside an enum", `{"type":"string","enum":["a"]}`, `""`, "is not one of"},
		{"null outside an enum", `{"enum":["a"]}`, `null`, "is not one of"},
		{"a keyword the emitter never writes", `{"minLength":1}`, `"x"`, "minLength"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validate([]byte(tt.schema), []byte(tt.instance))
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error %q lacks %q", err, tt.want)
			}
		})
	}
}

func TestValidatorAcceptsEnumValues(t *testing.T) {
	schema := `{"type":"string","enum":["a","b"]}`
	for _, inst := range []string{`"a"`, `"b"`} {
		if err := validate([]byte(schema), []byte(inst)); err != nil {
			t.Errorf("%s: %v", inst, err)
		}
	}
}

func TestValidatorAcceptsTheBoundsThemselves(t *testing.T) {
	schema := `{"type":"integer","minimum":-9223372036854775808,"maximum":9223372036854775807}`
	for _, inst := range []string{`-9223372036854775808`, `9223372036854775807`} {
		if err := validate([]byte(schema), []byte(inst)); err != nil {
			t.Errorf("%s: %v", inst, err)
		}
	}
	u := `{"type":"integer","minimum":0,"maximum":18446744073709551615}`
	if err := validate([]byte(u), []byte(`18446744073709551615`)); err != nil {
		t.Error(err)
	}
}

func TestValidatorFollowsRefs(t *testing.T) {
	schema := `{"$ref":"#/$defs/D","$defs":{"D":{"type":"object","properties":{"n":{"type":"integer"}}}}}`
	if err := validate([]byte(schema), []byte(`{"n":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := validate([]byte(schema), []byte(`{"n":"x"}`)); err == nil {
		t.Fatal("accepted a string for an integer behind a $ref")
	}
}
