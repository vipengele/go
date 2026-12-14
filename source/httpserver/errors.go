package httpserver

import (
	"bytes"
	"net/http"

	"go.vipengele.org/commons/envelope"
)

// errorSchema is the schema version of the error envelope.
const errorSchema = 1

type errorPayload struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// envelopeBody returns the JSON envelope {"error":{"code":code,"message":message}}, written by
// envelope.Write at schema 1.
func envelopeBody(code, message string) []byte {
	var body bytes.Buffer
	payload := errorPayload{Error: errorBody{Code: code, Message: message}}
	// envelope.Write into a bytes.Buffer of a struct of two strings at schema 1 cannot fail.
	_ = envelope.Write(&body, errorSchema, payload)
	return body.Bytes()
}

// envelopeHandler is the built-in error handler, last in every chain: it handles every rejection
// and answers it with the rejection's status and the envelope of its code and message, with
// "X-Content-Type-Options: nosniff" so no browser sniffs the body as HTML. The cause is never
// rendered.
type envelopeHandler struct{}

func (envelopeHandler) Order() int { return OrderDefault }

func (envelopeHandler) Handles(*http.Request, *Rejection) bool { return true }

func (envelopeHandler) Handle(_ *http.Request, rej *Rejection, resp *Response) {
	resp.Status(rej.Status)
	resp.Header().Set("X-Content-Type-Options", "nosniff")
	resp.Body("application/json", envelopeBody(string(rej.Code), rej.Message))
}
