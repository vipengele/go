package rest

import (
	"bytes"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
)

func TestAPageWhosePathDoesNotParseIsAnError(t *testing.T) {
	s := newServer(t, answer(200, ""))
	c := newClient(t, s.URL, WithWebURL(s.URL))

	resp, err := c.Page(t.Context(), "/%zz")
	if resp != nil || err == nil || !strings.Contains(err.Error(), "GET /%zz") || len(s.received()) != 0 {
		t.Errorf("Page() = %v, %v after %d requests, want an error naming the path and none sent", resp, err, len(s.received()))
	}
}

func TestAPageIsLoggedByTheLoggerOfTheClient(t *testing.T) {
	var log bytes.Buffer

	logger, err := logging.New(logging.Options{Writer: &log})
	if err != nil {
		t.Fatal(err)
	}

	s := newServer(t, answer(200, ""))
	c := newClient(t, s.URL, WithWebURL(s.URL), WithLogger(logger))

	if _, err := c.Page(t.Context(), "/o/r"); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(log.String(), "http request") {
		t.Errorf("records = %s, want one of the page", log.String())
	}
}
