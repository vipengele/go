package httpclient

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestConfigErrorMatchesWhenWrapped(t *testing.T) {
	err := fmt.Errorf("build: %w", &ConfigError{Field: "Timeout", Reason: "must not be negative"})

	var ce *ConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("errors.As did not match %v", err)
	}

	if ce.Field != "Timeout" || ce.Reason != "must not be negative" {
		t.Errorf("got %+v", ce)
	}

	want := "httpclient: invalid configuration: Timeout: must not be negative"
	if got := ce.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestDuplicateOrderErrorMatchesWhenWrapped(t *testing.T) {
	err := fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", &DuplicateOrderError{Order: 3, Names: []string{"retry", "auth"}}))

	var de *DuplicateOrderError
	if !errors.As(err, &de) {
		t.Fatalf("errors.As did not match %v", err)
	}

	if de.Order != 3 || len(de.Names) != 2 || de.Names[0] != "retry" || de.Names[1] != "auth" {
		t.Errorf("got %+v", de)
	}

	want := "httpclient: filters retry, auth share order 3"
	if got := de.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestErrorTypesDoNotMatchEachOther(t *testing.T) {
	var ce *ConfigError
	if errors.As(error(&DuplicateOrderError{}), &ce) {
		t.Error("a DuplicateOrderError matched as a ConfigError")
	}

	var de *DuplicateOrderError
	if errors.As(error(&ConfigError{}), &de) {
		t.Error("a ConfigError matched as a DuplicateOrderError")
	}

	var re *RedirectHostError
	if errors.As(error(&ConfigError{}), &re) {
		t.Error("a ConfigError matched as a RedirectHostError")
	}

	var se *StatusError
	if errors.As(error(&ResponseTooLargeError{}), &se) {
		t.Error("a ResponseTooLargeError matched as a StatusError")
	}

	var tl *ResponseTooLargeError
	if errors.As(error(&StatusError{}), &tl) {
		t.Error("a StatusError matched as a ResponseTooLargeError")
	}
}

func TestResponseTooLargeErrorNamesTheLimit(t *testing.T) {
	err := fmt.Errorf("decode: %w", &ResponseTooLargeError{Limit: 1024})

	var tl *ResponseTooLargeError
	if !errors.As(err, &tl) {
		t.Fatalf("errors.As did not match %v", err)
	}

	want := "httpclient: response body exceeds the limit of 1024 bytes"
	if got := tl.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestStatusErrorNamesMethodURLAndStatusButNotTheBody(t *testing.T) {
	se := &StatusError{
		Method:     http.MethodPut,
		StatusCode: http.StatusConflict,
		URL:        "https://api.example.com/items/7",
		Response: &http.Response{
			StatusCode: http.StatusConflict,
			Body:       io.NopCloser(strings.NewReader("version mismatch")),
		},
	}

	err := fmt.Errorf("save: %w", se)

	var got *StatusError
	if !errors.As(err, &got) || got != se {
		t.Fatalf("errors.As did not match %v", err)
	}

	want := "httpclient: PUT https://api.example.com/items/7: status 409"
	if se.Error() != want {
		t.Errorf("Error() = %q, want %q", se.Error(), want)
	}

	if strings.Contains(fmt.Sprintf("%+v", err), "version mismatch") {
		t.Error("the error text quotes the body")
	}
}
