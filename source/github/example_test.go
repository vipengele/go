package github_test

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.vipengele.org/github"
)

func ExampleNewReadClient() {
	client, err := github.NewReadClient("my-tool/1.0", "",
		github.WithAPIURL("https://github.example.com/api/v3"),
		github.WithTimeout(10*time.Second))
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(client != nil)
	// Output: true
}

// A RateLimitError and a TokenRejectedError each wrap a *StatusError, so they are asked for first.
func ExampleStatusError() {
	describe := func(err error) string {
		var (
			limited  *github.RateLimitError
			rejected *github.TokenRejectedError
			status   *github.StatusError
		)

		switch {
		case errors.As(err, &limited):
			return "rate limited until " + limited.RetryAt.Format(time.RFC3339)
		case errors.As(err, &rejected):
			return "the credentials were rejected"
		case errors.Is(err, github.ErrNotFound):
			return "not found"
		case errors.Is(err, github.ErrForbidden):
			return "forbidden"
		case errors.As(err, &status):
			return fmt.Sprintf("status %d", status.StatusCode)
		default:
			return "no answer from GitHub"
		}
	}

	fmt.Println(describe(&github.StatusError{StatusCode: http.StatusNotFound}))
	fmt.Println(describe(&github.StatusError{StatusCode: http.StatusBadGateway}))
	// Output:
	// not found
	// status 502
}
