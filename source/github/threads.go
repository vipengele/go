package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	maxGraphQLPageSize     = 100
	defaultThreadPageSize  = 25
	defaultThreadComments  = 3 // the comments that come with each thread
	defaultCommentPageSize = 50

	threadCommentsPage = `{
		nodes { fullDatabaseId author { __typename login
			... on User { databaseId } ... on Bot { databaseId }
			... on Organization { databaseId } ... on Mannequin { databaseId }
		} authorAssociation body url createdAt }
		pageInfo { hasNextPage endCursor }
	}`

	reviewThreadsText = `($owner: String!, $repo: String!, $number: Int!, $threads: Int!, $comments: Int!, $cursor: String) {
	repository(owner: $owner, name: $repo) { pullRequest(number: $number) {
		reviewThreads(first: $threads, after: $cursor) {
			nodes { id path isResolved isOutdated comments(first: $comments) ` + threadCommentsPage + ` }
			pageInfo { hasNextPage endCursor }
		}
	} }
}`

	// The verb is the default of $cursor, a string literal: the first page QueryPages reads, which
	// carries no cursor, starts there.
	threadCommentsText = `($thread: ID!, $comments: Int!, $cursor: String = %s) {
	node(id: $thread) { ... on PullRequestReviewThread {
		comments(first: $comments, after: $cursor) ` + threadCommentsPage + `
	} }
}`
)

// A ReviewThread is a conversation on the diff of a pull request, with every comment in it. ID is its
// GraphQL node id.
type ReviewThread struct {
	ID       string
	Path     string
	Resolved bool
	Outdated bool
	Comments []ReviewThreadComment
}

// A ReviewThreadComment is a comment of a ReviewThread. ID is the one ReviewComments gives for the
// same comment, and zero when GitHub names none.
type ReviewThreadComment struct {
	ID                int64
	Author            Actor
	AuthorAssociation string
	Body              string
	URL               string
	CreatedAt         time.Time
}

// ReviewThreads lists the review threads of the pull request of number, each with all its comments.
//
// The PageSize of opts, at most 100, is how many threads one request asks for, how many comments come
// with each of them, and how many one request asks for of the rest of a thread. When it is zero, these
// are 25, 3 and 50. MaxPages bounds the pages of threads and, for each thread, the pages of comments
// after the one that comes with the thread. More to read past either bound is a *PageLimitError. The
// remedy for a *httpclient.ResponseTooLargeError is a smaller PageSize.
func (r reads) ReviewThreads(ctx context.Context, owner, repo string, number int, opts ListOptions) ([]ReviewThread, error) {
	if opts.PageSize < 0 || opts.PageSize > maxGraphQLPageSize {
		return nil, fmt.Errorf("github: the page size %d is not between 0 and %d", opts.PageSize, maxGraphQLPageSize)
	}

	threadSize, withThread, commentSize := opts.PageSize, opts.PageSize, opts.PageSize
	if opts.PageSize == 0 {
		threadSize, withThread, commentSize = defaultThreadPageSize, defaultThreadComments, defaultCommentPageSize
	}

	query := GraphQLQuery{Name: "ReviewThreads", Text: reviewThreadsText, Variables: map[string]any{
		"owner": owner, "repo": repo, "number": number, "threads": threadSize, "comments": withThread,
	}}
	threads := []ReviewThread{}

	err := r.QueryPages(ctx, query, opts.MaxPages, func(data json.RawMessage) (PageInfo, error) {
		var answer struct {
			Repository struct {
				PullRequest struct {
					ReviewThreads connection[threadNode]
				}
			}
		}
		if err := json.Unmarshal(data, &answer); err != nil {
			return PageInfo{}, fmt.Errorf("github: review threads: %w", err)
		}

		nodes, info, err := answer.Repository.PullRequest.ReviewThreads.page()
		if err != nil {
			return PageInfo{}, fmt.Errorf("github: review threads: %w", err)
		}

		for _, node := range nodes {
			comments, err := r.threadComments(ctx, node, commentSize, opts.MaxPages)
			if err != nil {
				return PageInfo{}, err
			}

			threads = append(threads, ReviewThread{
				ID: node.ID, Path: node.Path, Resolved: node.IsResolved, Outdated: node.IsOutdated, Comments: comments,
			})
		}

		return info, nil
	})
	if err != nil {
		return nil, err
	}

	return threads, nil
}

// threadComments returns the comments that came with thread and those of the pages after them.
func (r reads) threadComments(ctx context.Context, thread threadNode, pageSize, maxPages int) ([]ReviewThreadComment, error) {
	comments := []ReviewThreadComment{}

	add := func(c connection[threadCommentNode]) (PageInfo, error) {
		nodes, info, err := c.page()
		if err != nil {
			return PageInfo{}, fmt.Errorf("github: comments of review thread %s: %w", thread.ID, err)
		}

		for _, node := range nodes {
			comments = append(comments, node.comment())
		}

		return info, nil
	}

	info, err := add(thread.Comments)

	switch {
	case err != nil:
		return nil, err
	case !info.HasNextPage:
		return comments, nil
	case info.EndCursor == "":
		return nil, fmt.Errorf("github: comments of review thread %s: a page announces another without a cursor", thread.ID)
	}

	// A JSON string is a GraphQL string literal.
	start, err := json.Marshal(info.EndCursor)
	if err != nil {
		return nil, err
	}

	query := GraphQLQuery{Name: "ReviewThreadComments", Text: fmt.Sprintf(threadCommentsText, start), Variables: map[string]any{
		"thread": thread.ID, "comments": pageSize,
	}}

	err = r.QueryPages(ctx, query, maxPages, func(data json.RawMessage) (PageInfo, error) {
		var answer struct {
			Node struct {
				Comments connection[threadCommentNode]
			}
		}
		if err := json.Unmarshal(data, &answer); err != nil {
			return PageInfo{}, fmt.Errorf("github: comments of review thread %s: %w", thread.ID, err)
		}

		return add(answer.Node.Comments)
	})
	if err != nil {
		return nil, err
	}

	return comments, nil
}

// A connection is one page of a GraphQL connection.
type connection[T any] struct {
	Nodes    []*T
	PageInfo *PageInfo
}

// page returns the items of c and what follows them. GitHub's schema lets a connection, its nodes and
// each of them be null. Any of these is an error, since the page would read as shorter than it is.
func (c connection[T]) page() ([]T, PageInfo, error) {
	if c.Nodes == nil || c.PageInfo == nil {
		return nil, PageInfo{}, errors.New("the answer holds no nodes or no pageInfo")
	}

	items := make([]T, 0, len(c.Nodes))

	for _, node := range c.Nodes {
		if node == nil {
			return nil, PageInfo{}, errors.New("a node of the answer is null")
		}

		items = append(items, *node)
	}

	return items, *c.PageInfo, nil
}

type threadNode struct {
	ID         string
	Path       string
	IsResolved bool
	IsOutdated bool
	Comments   connection[threadCommentNode]
}

type threadCommentNode struct {
	// FullDatabaseID is a string in the answer: databaseId holds no more than 32 bits.
	FullDatabaseID    int64 `json:"fullDatabaseId,string"`
	Author            graphQLActor
	AuthorAssociation string
	Body              string
	URL               string
	CreatedAt         time.Time
}

func (n threadCommentNode) comment() ReviewThreadComment {
	return ReviewThreadComment{
		ID:                n.FullDatabaseID,
		Author:            n.Author.actor(),
		AuthorAssociation: n.AuthorAssociation,
		Body:              n.Body,
		URL:               n.URL,
		CreatedAt:         n.CreatedAt,
	}
}

// A graphQLActor is an account as GraphQL gives it: the Login of a bot has no [bot], and DatabaseID is
// zero for a type of account without one. It is empty for an account GitHub has deleted.
type graphQLActor struct {
	DatabaseID int64 `json:"databaseId"`
	Login      string
	Typename   string `json:"__typename"`
}

// actor returns a with the Login of a bot followed by [bot].
func (a graphQLActor) actor() Actor {
	if a.Typename == "Bot" {
		a.Login += "[bot]"
	}

	return Actor{ID: a.DatabaseID, Login: a.Login, Type: a.Typename}
}
