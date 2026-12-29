package github_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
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

func ExampleReadClient_LatestRelease() {
	client, err := github.NewReadClient("my-tool/1.0", "")
	if err != nil {
		fmt.Println(err)

		return
	}

	release, err := client.LatestRelease(context.Background(), "owner", "repo")

	switch {
	case errors.Is(err, github.ErrNotFound):
		fmt.Println("no release")
	case err != nil:
		fmt.Println(err)
	default:
		fmt.Println(release.TagName, len(release.Assets))
	}
}

func ExampleReadClient_ReleaseByTag() {
	client, err := github.NewReadClient("my-tool/1.0", "")
	if err != nil {
		fmt.Println(err)

		return
	}

	release, err := client.ReleaseByTag(context.Background(), "owner", "repo", "v1.2.3")
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(release.Name, release.PublishedAt)
}

func ExampleReadClient_Releases() {
	client, err := github.NewReadClient("my-tool/1.0", "")
	if err != nil {
		fmt.Println(err)

		return
	}

	releases, err := client.Releases(context.Background(), "owner", "repo", github.ListOptions{})
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(len(releases))
}

// Breaking out of the loop reads no further page.
func ExampleReadClient_ReleasePages() {
	client, err := github.NewReadClient("my-tool/1.0", "")
	if err != nil {
		fmt.Println(err)

		return
	}

	for page, err := range client.ReleasePages(context.Background(), "owner", "repo", github.ListOptions{PageSize: 30}) {
		if err != nil {
			fmt.Println(err)

			return
		}

		for _, release := range page {
			if !release.Draft && !release.Prerelease {
				fmt.Println(release.TagName)

				return
			}
		}
	}
}

// The API is asked only when the web page names no release.
func ExampleReadClient_LatestReleaseTag() {
	client, err := github.NewReadClient("my-tool/1.0", "")
	if err != nil {
		fmt.Println(err)

		return
	}

	ctx := context.Background()
	tag, _, err := client.LatestReleaseTag(ctx, "owner", "repo")

	var unexpected *github.UnexpectedRedirectError
	if errors.As(err, &unexpected) {
		var release *github.Release
		if release, err = client.LatestRelease(ctx, "owner", "repo"); err == nil {
			tag = release.TagName
		}
	}

	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(tag)
}

// The file is complete only when Download returns no error. Its content is still to be checked,
// against a checksum or a signature, before it is used.
func ExampleReadClient_Download() {
	client, err := github.NewReadClient("my-tool/1.0", "")
	if err != nil {
		fmt.Println(err)

		return
	}

	file, err := os.CreateTemp("", "asset-*")
	if err != nil {
		fmt.Println(err)

		return
	}

	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()

	n, err := client.Download(context.Background(),
		"https://github.com/owner/repo/releases/download/v1.2.3/tool.tar.gz", file,
		github.DownloadOptions{MaxBytes: 100 << 20})
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(n)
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

// A review that fails with a 5xx or a lost connection may have been submitted, so it is not sent
// again without looking.
func ExampleClient_CreateReview() {
	client, err := github.NewClient("my-tool/1.0", github.Token(os.Getenv("GITHUB_TOKEN")))
	if err != nil {
		fmt.Println(err)

		return
	}

	review, err := client.CreateReview(context.Background(), "owner", "repo", 1, github.NewReview{
		Event: "COMMENT",
		Body:  "One remark.",
		Comments: []github.NewReviewComment{
			{Path: "main.go", Line: 12, Side: "RIGHT", Body: "This error is dropped."},
		},
	})
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(review.URL)
}
