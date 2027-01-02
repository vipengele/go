package github

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/commons/logging"
)

// A writeCall makes one write, and answer is what GitHub answers it with when it succeeds.
type writeCall struct {
	status int
	answer string
	call   func(context.Context, *Client) error
}

// A sleepClock is a manual clock on which every sleep ends at once, moving the clock by its length.
type sleepClock struct{ *clocktest.Manual }

func (c sleepClock) Sleep(ctx context.Context, d time.Duration) error {
	c.Advance(d)

	return ctx.Err()
}

// A write is sent again only after a rate limit, which GitHub answers without doing the work. After a
// 5xx or a lost connection it may have been done, so a second request could make the change twice.
func TestAWriteIsSentAgainOnlyAfterARateLimit(t *testing.T) {
	writes := map[string]writeCall{
		"AddLabels": {http.StatusOK, `[]`, func(ctx context.Context, c *Client) error {
			_, err := c.AddLabels(ctx, "o", "r", 3, []string{"bug"})
			return err
		}},
		"CreateCommitStatus": {http.StatusCreated, `{}`, func(ctx context.Context, c *Client) error {
			_, err := c.CreateCommitStatus(ctx, "o", "r", "abc", NewCommitStatus{State: "success"})
			return err
		}},
		"CreateFileComment": {http.StatusCreated, reviewCommentAnswer, func(ctx context.Context, c *Client) error {
			_, err := c.CreateFileComment(ctx, "o", "r", 3, NewFileComment{CommitID: "abc", Path: "a.go", Body: "b"})
			return err
		}},
		"CreateIssueComment": {http.StatusCreated, issueCommentAnswer, func(ctx context.Context, c *Client) error {
			_, err := c.CreateIssueComment(ctx, "o", "r", 3, "hello")
			return err
		}},
		"CreateLabel": {http.StatusCreated, `{}`, func(ctx context.Context, c *Client) error {
			_, err := c.CreateLabel(ctx, "o", "r", NewLabel{Name: "bug"})
			return err
		}},
		"CreateReview": {http.StatusOK, `{}`, func(ctx context.Context, c *Client) error {
			_, err := c.CreateReview(ctx, "o", "r", 3, NewReview{Event: "COMMENT", Body: "b"})
			return err
		}},
		"DeleteLabel": {http.StatusNoContent, "", func(ctx context.Context, c *Client) error {
			return c.DeleteLabel(ctx, "o", "r", "bug")
		}},
		"DeleteReviewComment": {http.StatusNoContent, "", func(ctx context.Context, c *Client) error {
			return c.DeleteReviewComment(ctx, "o", "r", 5)
		}},
		"DispatchWorkflow": {http.StatusNoContent, "", func(ctx context.Context, c *Client) error {
			_, err := c.DispatchWorkflow(ctx, "o", "r", "ci.yml", WorkflowDispatch{Ref: "main"})
			return err
		}},
		"RemoveLabel": {http.StatusOK, `[]`, func(ctx context.Context, c *Client) error {
			return c.RemoveLabel(ctx, "o", "r", 3, "bug")
		}},
		"ReplyToReviewComment": {http.StatusCreated, reviewCommentAnswer, func(ctx context.Context, c *Client) error {
			_, err := c.ReplyToReviewComment(ctx, "o", "r", 3, 5, "yes")
			return err
		}},
		"UpdateIssue": {http.StatusOK, `{}`, func(ctx context.Context, c *Client) error {
			_, err := c.UpdateIssue(ctx, "o", "r", 3, IssueUpdate{})
			return err
		}},
		"UpdateIssueComment": {http.StatusOK, issueCommentAnswer, func(ctx context.Context, c *Client) error {
			_, err := c.UpdateIssueComment(ctx, "o", "r", 7, "edited")
			return err
		}},
		"UpdateLabel": {http.StatusOK, `{}`, func(ctx context.Context, c *Client) error {
			_, err := c.UpdateLabel(ctx, "o", "r", "bug", LabelUpdate{Color: "ff0000"})
			return err
		}},
	}

	// TestOnlyAClientHasTheWrites holds every method of Client that ReadClient lacks to be a write.
	reads := methodNames(&ReadClient{})
	want := slices.DeleteFunc(methodNames(&Client{}), func(name string) bool { return slices.Contains(reads, name) })

	if got := slices.Sorted(maps.Keys(writes)); !slices.Equal(got, want) {
		t.Fatalf("the writes tried are %v, want every write of Client %v", got, want)
	}

	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			t.Run("502", func(t *testing.T) {
				c, requests := answeringInTurn(t, func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) })

				err := write.call(t.Context(), c)

				var status *StatusError
				if !errors.As(err, &status) || status.StatusCode != http.StatusBadGateway {
					t.Errorf("err = %v, want a *StatusError of 502", err)
				}

				if got := requests(); len(got) != 1 {
					t.Errorf("requests = %q, want one", got)
				}
			})

			t.Run("a dropped connection", func(t *testing.T) {
				c, requests := answeringInTurn(t, func(http.ResponseWriter) { panic(http.ErrAbortHandler) })

				if err := write.call(t.Context(), c); err == nil {
					t.Error("err = nil, want the lost connection")
				}

				if got := requests(); len(got) != 1 {
					t.Errorf("requests = %q, want one", got)
				}
			})

			t.Run("a rate limit", func(t *testing.T) {
				c, requests := answeringInTurn(t,
					func(w http.ResponseWriter) {
						w.Header().Set("Retry-After", "30")
						w.WriteHeader(http.StatusTooManyRequests)
					},
					func(w http.ResponseWriter) {
						w.WriteHeader(write.status)
						_, _ = io.WriteString(w, write.answer)
					})

				if err := write.call(t.Context(), c); err != nil {
					t.Errorf("err = %v", err)
				}

				if got := requests(); len(got) != 2 || got[0] != got[1] {
					t.Errorf("requests = %q, want the same one twice", got)
				}
			})
		})
	}
}

// answeringInTurn returns a Client on a sleepClock, of a server that gives its nth request the nth answer and
// every later one the last, and a function that returns the requests the server got, each as its
// method, its escaped path and the body sent.
func answeringInTurn(t *testing.T, answers ...func(http.ResponseWriter)) (*Client, func() []string) {
	t.Helper()

	var (
		mu       sync.Mutex
		requests []string
	)

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}

		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.RequestURI()+" "+string(sent))
		answer := answers[min(len(requests), len(answers))-1]
		mu.Unlock()

		answer(w)
	}))
	t.Cleanup(s.Close)

	clk := sleepClock{clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))}

	c, err := NewClient("tool", Token(""), WithAPIURL(s.URL), WithLogger(logging.Discard()), WithClock(clk))
	if err != nil {
		t.Fatal(err)
	}

	return c, func() []string {
		mu.Lock()
		defer mu.Unlock()

		return slices.Clone(requests)
	}
}
