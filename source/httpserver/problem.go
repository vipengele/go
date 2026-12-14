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
// message as detail, the request path as instance, the code, and request_id when the request
// has an X-Request-Id header. The cause is never rendered. A rejection whose status is not a
// final response status (0, or outside 200-599) is answered as a 500, and the body says 500.
func ProblemDetails() ErrorHandler { return problemDetails{} }

type problemDetails struct{}

// problemBody is the JSON of a problem details response.
type problemBody struct {
	Type      string `json:"type"`
	Title     string `json:"title"`
	Status    int    `json:"status"`
	Detail    string `json:"detail"`
	Instance  string `json:"instance"`
	Code      string `json:"code"`
	RequestID string `json:"request_id,omitempty"`
}

func (problemDetails) Order() int { return OrderProblemDetails }

func (problemDetails) Handles(*http.Request, *Rejection) bool { return true }

func (problemDetails) Handle(r *http.Request, rej *Rejection, resp *Response) {
	status := rej.Status
	if !answerable(status) {
		status = http.StatusInternalServerError
	}
	body, err := json.Marshal(problemBody{
		Type:      "about:blank",
		Title:     http.StatusText(status),
		Status:    status,
		Detail:    rej.Message,
		Instance:  r.URL.Path,
		Code:      string(rej.Code),
		RequestID: r.Header.Get("X-Request-Id"),
	})
	if err != nil {
		// A struct of strings and an int always marshals; the built-in handler answers if not.
		panic(err)
	}
	resp.Status(status)
	resp.Header().Set("X-Content-Type-Options", "nosniff")
	resp.Body("application/problem+json", body)
}
