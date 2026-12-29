package github_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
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

// memoryCache is a github.Cache that lasts as long as the process. It serves one credential.
type memoryCache struct {
	entries sync.Map
}

func (c *memoryCache) Get(_ context.Context, url string) (github.CachedResponse, bool) {
	entry, ok := c.entries.Load(url)
	if !ok {
		return github.CachedResponse{}, false
	}

	return entry.(github.CachedResponse), true
}

func (c *memoryCache) Put(_ context.Context, url string, r github.CachedResponse) error {
	c.entries.Store(url, r)

	return nil
}

func ExampleWithCache() {
	client, err := github.NewReadClient("my-tool/1.0", "", github.WithCache(&memoryCache{}))
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(client != nil)
	// Output: true
}

func ExampleReadClient_ReviewThreads() {
	client, err := github.NewReadClient("my-tool/1.0", "")
	if err != nil {
		fmt.Println(err)

		return
	}

	threads, err := client.ReviewThreads(context.Background(), "owner", "repo", 1, github.ListOptions{})
	if err != nil {
		fmt.Println(err)

		return
	}

	// Whom to trust is the caller's decision, made on the author's database id. A deleted or unknown
	// author has the id zero, which names no account.
	const trustedID int64 = 1234567

	for _, thread := range threads {
		for _, comment := range thread.Comments {
			if !thread.Resolved && comment.Author.ID != 0 && comment.Author.ID == trustedID {
				fmt.Println(thread.Path, comment.URL)
			}
		}
	}
}

func ExampleReadClient_FileContent() {
	client, err := github.NewReadClient("my-tool/1.0", "")
	if err != nil {
		fmt.Println(err)

		return
	}

	// A file longer than the cap is an error, never a cut file.
	content, err := client.FileContent(context.Background(), "owner", "repo", "docs/README.md", "main", 1<<20)
	if errors.Is(err, github.ErrNotFound) {
		fmt.Println("no such file, or one the token cannot see")

		return
	}

	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Printf("%s", content)
}
