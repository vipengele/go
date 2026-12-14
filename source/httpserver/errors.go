package httpserver

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"

	"go.vipengele.org/commons/envelope"
)

// ErrNilServer is what Start, StartListener, Serve and ServeListener return for a nil
// *http.Server.
var ErrNilServer = errors.New("httpserver: nil http server")

// ErrNilListener is what StartListener and ServeListener return for a nil listener.
var ErrNilListener = errors.New("httpserver: nil listener")

// ErrNoCertificate is what Start, StartListener, Serve and ServeListener return for a server whose
// TLSConfig has no Certificates, GetCertificate or GetConfigForClient: such a server has no
// certificate to present.
var ErrNoCertificate = errors.New("httpserver: tls config has no certificate")

// ErrDrainTimeout is matched by the error of Serve and ServeListener when the grace ended before
// the drain did and the server was closed.
var ErrDrainTimeout = errors.New("httpserver: drain timed out")

// PanicError reports a panic recovered from Serve. Value is what was passed to panic and Stack is
// the stack of the panicking goroutine.
type PanicError struct {
	Value any
	Stack []byte
}

// Error names the panic value.
func (e *PanicError) Error() string {
	return fmt.Sprintf("httpserver: serve panicked: %v", e.Value)
}

// Unwrap returns the panic value when it is an error, and nil otherwise.
func (e *PanicError) Unwrap() error {
	err, _ := e.Value.(error)
	return err
}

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
// and answers it with the rejection's status and the envelope of its code and message. The cause
// is never rendered.
type envelopeHandler struct{}

func (envelopeHandler) Order() int { return OrderDefault }

func (envelopeHandler) Handles(*http.Request, *Rejection) bool { return true }

func (envelopeHandler) Handle(_ *http.Request, rej *Rejection, resp *Response) {
	resp.Status(rej.Status)
	resp.Body("application/json", envelopeBody(string(rej.Code), rej.Message))
}
