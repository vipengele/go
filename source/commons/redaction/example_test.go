package redaction_test

import (
	"fmt"
	"net/http"

	"go.vipengele.org/commons/redaction"
)

// A request body is redacted under the name Rules and, being JSON, the path Rules.
func ExampleRedactor_Content() {
	r := redaction.New(redaction.NewRedaction().
		Keys("password").
		Add(redaction.NewRule(redaction.Path("$.card.holder"), redaction.Marker("holder"))))

	body := []byte(`{"user":"ada","password":"s3cret","card":{"holder":"Ada Lovelace"}}`)
	out, redacted, err := r.Content("application/json; charset=utf-8", body)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(out))
	fmt.Println(redacted)
	// Output:
	// {"user":"ada","password":"[REDACTED]","card":{"holder":"[REDACTED:holder]"}}
	// true
}

// A header map is redacted by Value, which returns it as an http.Header.
func ExampleRedactor_Value() {
	r := redaction.New(redaction.NewRedaction().HTTP())

	res, err := r.Value(http.Header{
		"Accept":        {"application/json"},
		"Authorization": {"Bearer abc123"},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	header := res.Value.(http.Header)
	fmt.Println(header.Get("Accept"))
	fmt.Println(header.Get("Authorization"))
	fmt.Println(res.Redacted)
	// Output:
	// application/json
	// [REDACTED:credential]
	// true
}

// Partial keeps the ends of a value, enough to tell one account from another, and masks the rest.
func ExamplePartial() {
	r := redaction.New(redaction.NewRedaction().
		Add(redaction.NewRule(redaction.Name("account_number"), redaction.Partial("account"))))

	res := r.String("account_number: 0000-1111-2222-3333")
	fmt.Println(res.Value)
	// Output:
	// account_number: 000**************33
}
