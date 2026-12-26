package openapi

import "testing"

func TestOnlyAnAbsentOrEmptySecurityListOpens(t *testing.T) {
	const schemes = `"components":{"securitySchemes":{
		"oauth":{"type":"oauth2","flows":{"clientCredentials":{"tokenUrl":"https://example.com","scopes":{"a":""}}}},
		"key":{"type":"apiKey","in":"header","name":"K"}}}`
	tests := []struct {
		name          string
		document, own string // the security members, or empty for none
		open          bool
	}{
		{"none", ``, ``, true},
		{"inherited", `[{"oauth":["a"]}]`, ``, false},
		{"own only", ``, `[{"oauth":["a"]}]`, false},
		{"own empty list opens", `[{"oauth":["a"]}]`, `[]`, true},
		{"own secures beside an empty list of the document", `[]`, `[{"oauth":["a"]}]`, false},
		{"empty list of the document opens", `[]`, ``, true},
		{"empty alternative alone", ``, `[{}]`, false},
		{"empty alternative beside another", ``, `[{},{"oauth":["a"]}]`, false},
		{"inherited empty alternative", `[{}]`, ``, false},
		{"no scopes", ``, `[{"key":[]}]`, false},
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
			if got := operations[0].open; got != test.open {
				t.Errorf("open = %t, want %t", got, test.open)
			}
		})
	}
}
