package github

import (
	"context"
	"fmt"
	"strconv"
	"time"
)

// maxPullRequestFiles is the most files GitHub lists for a pull request. It ends the list there
// without saying that the pull request has more.
const maxPullRequestFiles = 3000

// A Repository names a repository as owner/name.
type Repository struct {
	FullName string `json:"full_name"`
}

// A Branch is one end of a pull request or the base of a stack. Repo is empty when GitHub gives no
// full name for a repository, as for the head of a pull request whose fork is deleted and for every
// branch of a PullRequestStack.
type Branch struct {
	Ref  string     `json:"ref"`
	SHA  string     `json:"sha"`
	Repo Repository `json:"repo"`
}

// A PullRequest is a pull request. Stack is nil when it is in no stack.
type PullRequest struct {
	State  string    `json:"state"`
	Merged bool      `json:"merged"`
	Draft  bool      `json:"draft"`
	Title  string    `json:"title"`
	Base   Branch    `json:"base"`
	Head   Branch    `json:"head"`
	Stack  *StackRef `json:"stack"`
}

// A StackRef names the stack a pull request is in and the branch that stack is based on.
type StackRef struct {
	Number int    `json:"number"`
	Base   Branch `json:"base"`
}

// A PullRequestStack is a stack of pull requests.
type PullRequestStack struct {
	Open         bool                 `json:"open"`
	Base         Branch               `json:"base"`
	PullRequests []StackedPullRequest `json:"pull_requests"`
}

// A StackedPullRequest is a pull request of a stack. MergedAt is zero when it is not merged.
type StackedPullRequest struct {
	Number   int       `json:"number"`
	State    string    `json:"state"`
	MergedAt time.Time `json:"merged_at"`
	Head     Branch    `json:"head"`
}

// A PullRequestFile is a file a pull request changes. PreviousFilename is empty unless the file has
// another name in the base.
type PullRequestFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	Status           string `json:"status"`
}

// PullRequest reads the pull request of number.
func (r reads) PullRequest(ctx context.Context, owner, repo string, number int) (*PullRequest, error) {
	return get[PullRequest](ctx, r.rest, repoPath(owner, repo, "pulls/"+strconv.Itoa(number)))
}

// PullRequestStack reads the stack of number, which is the number of a stack and not of a pull
// request.
func (r reads) PullRequestStack(ctx context.Context, owner, repo string, number int) (*PullRequestStack, error) {
	path := repoPath(owner, repo, "stacks/"+strconv.Itoa(number))

	stack, err := get[PullRequestStack](ctx, r.rest, path)
	if err != nil {
		return nil, err
	}

	if stack.PullRequests == nil {
		return nil, fmt.Errorf("github: get %s: the answer holds no pull_requests", path)
	}

	return stack, nil
}

// PullRequestFiles lists the files the pull request of number changes. GitHub lists 3000 at most, so
// a list of that length is an error: it cannot be told from a list that is cut.
func (r reads) PullRequestFiles(ctx context.Context, owner, repo string, number int, opts ListOptions) ([]PullRequestFile, error) {
	path := repoPath(owner, repo, "pulls/"+strconv.Itoa(number)+"/files")

	files, err := list[PullRequestFile](ctx, r.rest, path, opts)
	if err != nil {
		return nil, err
	}

	if len(files) >= maxPullRequestFiles {
		return nil, fmt.Errorf("github: list %s: GitHub lists %d files at most, so the list may be cut", path, maxPullRequestFiles)
	}

	return files, nil
}
