package httpclient

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// A requestBody describes the body of a Request. Exactly one of encode and open is set, except in
// the body of Body(nil, ...), which has neither and is refused by send.
type requestBody struct {
	// contentType is the Content-Type the body sets, empty for none.
	contentType string

	// encode returns the bytes of the body, once per send; every attempt within that send replays
	// the same bytes.
	encode func() ([]byte, error)

	// open returns a new reader of the body for the first attempt and for every replay.
	open func() (io.ReadCloser, error)
}

// jsonBody returns the body that is v encoded as JSON at each send.
func jsonBody(v any) *requestBody {
	return &requestBody{
		contentType: "application/json",
		encode: func() ([]byte, error) {
			return json.Marshal(v)
		},
	}
}

// bytesBody returns the body that is data, which the caller no longer changes.
func bytesBody(data []byte, contentType string) *requestBody {
	return &requestBody{
		contentType: contentType,
		encode: func() ([]byte, error) {
			return data, nil
		},
	}
}

// funcBody returns the body that open produces for each attempt.
func funcBody(open func() (io.ReadCloser, error), contentType string) *requestBody {
	return &requestBody{contentType: contentType, open: open}
}

// prepare returns the GetBody of one send and the body's length, or 0 when it is unknown. An
// encoded body is encoded here, once, and an encoding error comes back wrapped.
func (b *requestBody) prepare() (func() (io.ReadCloser, error), int64, error) {
	switch {
	case b.encode != nil:
		data, err := b.encode()
		if err != nil {
			return nil, 0, fmt.Errorf("httpclient: encode the request body: %w", err)
		}

		if len(data) == 0 {
			return func() (io.ReadCloser, error) { return http.NoBody, nil }, 0, nil
		}

		return func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		}, int64(len(data)), nil
	case b.open != nil:
		open := b.open

		return func() (io.ReadCloser, error) {
			rc, err := open()
			if err != nil {
				return nil, err
			}

			if rc == nil {
				return http.NoBody, nil
			}

			return rc, nil
		}, 0, nil
	default:
		return nil, 0, &ConfigError{Field: "Body", Reason: "the body function is nil"}
	}
}
