package openapi

import (
	"reflect"
	"testing"
)

func TestSecurityOf(t *testing.T) {
	const schemes = `"components":{"securitySchemes":{
		"oauth":{"type":"oauth2","flows":{"clientCredentials":{"tokenUrl":"https://example.com","scopes":{"a":"","b":"","c":""}}}},
		"key":{"type":"apiKey","in":"header","name":"K"}}}`
	secured := security{alternatives: [][]string{{"a"}}}
	tests := []struct {
		name          string
		document, own string // the security members, or empty for none
		want          security
	}{
		{"none", ``, ``, security{open: true}},
		{"inherited", `[{"oauth":["a"]}]`, ``, secured},
		{"own only", ``, `[{"oauth":["a"]}]`, secured},
		{"own replaces the document's", `[{"oauth":["b"]}]`, `[{"oauth":["a"]}]`, secured},
		{"own empty list opens", `[{"oauth":["a"]}]`, `[]`, security{open: true}},
		{"empty list of the document opens", `[]`, ``, security{open: true}},
		{"null is absent", `[{"oauth":["a"]}]`, `null`, secured},
		{"empty alternative alone", ``, `[{}]`, security{alternatives: [][]string{nil}}},
		{"empty alternative beside another", ``, `[{},{"oauth":["a"]}]`, security{alternatives: [][]string{nil, {"a"}}}},
		{"inherited empty alternative", `[{}]`, ``, security{alternatives: [][]string{nil}}},
		{"no scopes", ``, `[{"key":[]}]`, security{alternatives: [][]string{nil}}},
		{"schemes and scopes are all needed", ``, `[{"oauth":["b","a"],"key":["c","a"]}]`,
			security{alternatives: [][]string{{"a", "b", "c"}}}},
		{"alternatives", ``, `[{"oauth":["a"]},{"oauth":["b"]}]`, security{alternatives: [][]string{{"a"}, {"b"}}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			members, own := schemes, ``
			if test.document != "" {
				members += `,"security":` + test.document
			}
			if test.own != "" {
				own = `"security":` + test.own
			}
			operations, problems := loadStrings(t, document(members+`,"paths":{"/a":{"get":{`+own+`}}}`))
			if len(problems) != 0 {
				t.Fatal(problems)
			}
			if got := operations[0].security; !reflect.DeepEqual(got, test.want) {
				t.Errorf("security = %+v, want %+v", got, test.want)
			}
		})
	}
}
