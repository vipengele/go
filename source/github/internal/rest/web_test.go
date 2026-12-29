package rest

import (
	"bytes"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
)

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
