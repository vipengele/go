package rest

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
)

func TestStatusErrorMessage(t *testing.T) {
	tests := map[string]struct {
		body    string
		message string
		details []ErrorDetail
	}{
		"a message alone": {`{"message":"Not Found"}`, "Not Found", nil},
		"entries of every form": {
			`{"message":"Validation Failed","errors":[
				{"resource":"Release","field":"tag_name","code":"already_exists"},
				{"resource":"Release","code":"custom","message":"Published releases need a tag"},
				{"resource":"Issue","code":"missing"},
				"a plain string"]}`,
			"Validation Failed: Release tag_name already_exists; Published releases need a tag; Issue missing; a plain string",
			[]ErrorDetail{
				{Resource: "Release", Field: "tag_name", Code: "already_exists"},
				{Resource: "Release", Code: "custom", Message: "Published releases need a tag"},
				{Resource: "Issue", Code: "missing"},
				{Message: "a plain string"},
			},
		},
		"entries without a message": {`{"errors":["only this"]}`, "only this", []ErrorDetail{{Message: "only this"}}},
		"errors that is no array":   {`{"errors":"text","message":"Bad"}`, "Bad", nil},
		"a body that is not JSON":   {`<html>`, "", nil},
		"a body past the cap":       {`{"message":"` + strings.Repeat("x", maxErrorBytes) + `"}`, "", nil},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, answer(422, tt.body))

			_, err := newClient(t, s.URL).Write(t.Context(), Request{Method: http.MethodPost, Path: "/repos/o/r?q=1"})

			var status *StatusError
			if !errors.As(err, &status) {
				t.Fatalf("err = %v", err)
			}

			if status.Method != "POST" || status.Path != "/repos/o/r" || status.StatusCode != 422 {
				t.Errorf("status = %+v", status)
			}

			text := tt.message
			if text == "" {
				text = "Unprocessable Entity"
			}

			if got, want := err.Error(), "github: POST /repos/o/r: status 422: "+text; got != want {
				t.Errorf("Error() = %q, want %q", got, want)
			}

			if status.Message != tt.message || !slices.Equal(status.Details, tt.details) {
				t.Errorf("message = %q, details = %+v", status.Message, status.Details)
			}
		})
	}
}

func TestErrorKinds(t *testing.T) {
	const suspended = `{"message":"This GitHub App installation is currently suspended."}`

	tests := map[string]struct {
		answer                                     http.HandlerFunc
		notFound, forbidden, rejected, rateLimited bool
		suspended                                  bool
	}{
		"300":              {answer: answer(300, "")},
		"404":              {answer: answer(404, ""), notFound: true},
		"403":              {answer: answer(403, ""), forbidden: true},
		"rate-limited 403": {answer: answer(403, "", "Retry-After", "5"), rateLimited: true},
		"401":              {answer: answer(401, ""), rejected: true},
		"suspended":        {answer: answer(403, suspended), forbidden: true, suspended: true},
		"403 with another message": {
			answer:    answer(403, `{"message":"Resource not accessible by integration"}`),
			forbidden: true,
		},
		"rate-limited, suspended message": {answer: answer(403, suspended, "Retry-After", "5"), rateLimited: true},
		"suspended message on a 404":      {answer: answer(404, suspended), notFound: true},
		"500":                             {answer: answer(500, "")},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, tt.answer)

			anonymous, err := New("a", nil, WithAPIURL(s.URL), WithLogger(logging.Discard()), WithRateLimitCeiling(0))
			if err != nil {
				t.Fatal(err)
			}

			for _, c := range []*Client{newClient(t, s.URL, WithRateLimitCeiling(0)), anonymous} {
				_, err := c.Write(t.Context(), Request{Method: "GET", Path: "/x"})

				var (
					status   *StatusError
					rejected *TokenRejectedError
					limit    *RateLimitError
				)

				if !errors.As(err, &status) {
					t.Fatalf("err = %v", err)
				}

				if errors.Is(err, ErrNotFound) != tt.notFound || errors.Is(err, ErrForbidden) != tt.forbidden {
					t.Errorf("err = %v matches the wrong sentinel", err)
				}

				if errors.Is(err, ErrSuspended) != tt.suspended {
					t.Errorf("err = %v: errors.Is(err, ErrSuspended) = %t", err, !tt.suspended)
				}

				if errors.As(err, &rejected) != (tt.rejected && c.authenticated) {
					t.Errorf("authenticated=%t: err = %T", c.authenticated, err)
				}

				if errors.As(err, &limit) != tt.rateLimited || limit != nil && limit.Authenticated != c.authenticated {
					t.Errorf("authenticated=%t: err = %+v", c.authenticated, err)
				}
			}
		})
	}
}

func TestPageLimitErrorMessage(t *testing.T) {
	tests := map[string]struct {
		err  *PageLimitError
		want string
	}{
		"no page size": {
			&PageLimitError{Path: "/graphql", MaxPages: 3},
			"github: list /graphql: more to read after 3 pages",
		},
		"a page size": {
			&PageLimitError{Path: "/x", PageSize: 2, MaxPages: 3},
			"github: list /x: more to read after 3 pages of 2 items",
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}
