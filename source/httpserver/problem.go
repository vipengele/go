package httpserver

import (
	"encoding/json"
	"net/http"
)

// ProblemDetails returns the error handler that answers every rejection as problem details,
// RFC 9457, in an application/problem+json body. It is of order OrderProblemDetails, so it
// answers before the built-in envelope handler and after handlers of a lower order.
//
// The body carries type "about:blank", the status text as title, the status, the rejection's
// message as detail, the request path as instance, the code, request_id when the request
// has an X-Request-Id header, and errors, the rejection's field errors, when it has any. The cause is never rendered. A rejection whose status is not a
// final response status (0, or outside 200-599) is answered as a 500, and the body says 500.
func ProblemDetails() ErrorHandler { return problemDetails{} }

type problemDetails struct{}

// problemBody is the JSON of a problem details response.
type problemBody struct {
	Type      string       `json:"type"`
	Title     string       `json:"title"`
	Status    int          `json:"status"`
	Detail    string       `json:"detail"`
	Instance  string       `json:"instance"`
	Code      string       `json:"code"`
	RequestID string       `json:"request_id,omitempty"`
	Errors    []FieldError `json:"errors,omitempty"`
}

func (problemDetails) Order() int { return OrderProblemDetails }

func (problemDetails) Handles(*http.Request, *Rejection) bool { return true }

func (problemDetails) Handle(r *http.Request, rej *Rejection, resp *Response) {
	status := rej.Status
	if !answerable(status) {
		status = http.StatusInternalServerError
	}
	// A struct of strings, an int and a slice of structs of strings always marshals, so the error is dropped.
	body, _ := json.Marshal(problemBody{
		Type:      "about:blank",
		Title:     http.StatusText(status),
		Status:    status,
		Detail:    rej.Message,
		Instance:  r.URL.Path,
		Code:      string(rej.Code),
		RequestID: r.Header.Get("X-Request-Id"),
		Errors:    rej.Errors,
	})
	resp.Status(status)
	resp.Body("application/problem+json", body)
}
