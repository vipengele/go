package conversational

import (
	"bytes"
	"encoding/json"
	"fmt"

	"go.vipengele.org/ai/core"
)

// codecVersion is the version of the JSON envelope [EncodeResponse] writes.
const codecVersion = 1

type wireResponseEnvelope struct {
	V       int             `json:"v"`
	Message json.RawMessage `json:"message"`
	Stop    StopReason      `json:"stop"`
	Usage   ai.Usage        `json:"usage"`
}

// EncodeResponse encodes r as a JSON object in the envelope {"v":1,…}, its message encoded as
// [ai.EncodeMessageBody] does. The output is not HTML-escaped. The error is an [*ai.UnknownContentError].
func EncodeResponse(r Response) ([]byte, error) {
	m, err := ai.EncodeMessageBody(r.Message)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// Escaping <, > and & would change the bytes of a stored document, the message's included.
	enc.SetEscapeHTML(false)
	// The envelope holds only numbers, strings and the raw JSON EncodeMessageBody produced, which always
	// encode to a buffer, so the Encode error is discarded.
	_ = enc.Encode(wireResponseEnvelope{V: codecVersion, Message: m, Stop: r.Stop, Usage: r.Usage})
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// DecodeResponse decodes the output of [EncodeResponse]. It returns an [*ai.UnsupportedVersionError] for an
// unknown version and an [*ai.UnknownContentError] for an unknown content type. An absent or null message is
// the zero ai.Message. A StopReason it does not know is returned as written.
func DecodeResponse(data []byte) (Response, error) {
	var e wireResponseEnvelope
	if err := json.Unmarshal(data, &e); err != nil {
		return Response{}, fmt.Errorf("conversational: decode response: %w", err)
	}
	if e.V != codecVersion {
		return Response{}, &ai.UnsupportedVersionError{Version: e.V}
	}
	var m ai.Message
	if e.Message != nil {
		var err error
		if m, err = ai.DecodeMessageBody(e.Message); err != nil {
			return Response{}, err
		}
	}
	return Response{Message: m, Stop: e.Stop, Usage: e.Usage}, nil
}
