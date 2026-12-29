package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// An Issue is an issue, or the issue side of a pull request, which GitHub also answers as an issue.
// StateReason is empty when GitHub gives none. Repository is the one the issue is in, which for a
// linked issue may be another than the one asked.
type Issue struct {
	ID            int64      `json:"id"`
	Number        int        `json:"number"`
	Title         string     `json:"title"`
	Body          string     `json:"body"`
	State         string     `json:"state"`
	StateReason   string     `json:"state_reason"`
	Author        Actor      `json:"user"`
	Labels        []Label    `json:"labels"`
	URL           string     `json:"html_url"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	Repository    Repository `json:"-"`
	IsPullRequest bool       `json:"-"`
}

// UnmarshalJSON decodes an issue as the REST API answers it, which names the repository only by its
// API URL and marks a pull request by a pull_request object.
func (i *Issue) UnmarshalJSON(data []byte) error {
	type fields Issue

	var answer struct {
		fields
		RepositoryURL string    `json:"repository_url"`
		PullRequest   *struct{} `json:"pull_request"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return err
	}

	*i = Issue(answer.fields)
	_, i.Repository.FullName, _ = strings.Cut(answer.RepositoryURL, "/repos/")
	i.IsPullRequest = answer.PullRequest != nil

	return nil
}

// An IssueComment is a comment on the conversation of an issue or a pull request.
type IssueComment struct {
	ID          int64     `json:"id"`
	Author      Actor     `json:"user"`
	Body        string    `json:"body"`
	URL         string    `json:"html_url"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	IssueNumber int       `json:"-"`
}

// UnmarshalJSON decodes a comment as the REST API answers it, which names the issue only by its API
// URL. A comment whose issue_url does not end in a number is an error.
func (c *IssueComment) UnmarshalJSON(data []byte) error {
	type fields IssueComment

	var answer struct {
		fields
		IssueURL string `json:"issue_url"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return err
	}

	*c = IssueComment(answer.fields)

	number, err := strconv.Atoi(answer.IssueURL[strings.LastIndex(answer.IssueURL, "/")+1:])
	if err != nil {
		return fmt.Errorf("github: the issue_url %q of a comment ends in no issue number", answer.IssueURL)
	}

	c.IssueNumber = number

	return nil
}

// An IssueEvent is something that happened to an issue. Event names what, and any name GitHub gives is
// returned. Label is empty unless the event is about a label.
type IssueEvent struct {
	ID        int64     `json:"id"`
	Event     string    `json:"event"`
	Actor     Actor     `json:"actor"`
	Label     Label     `json:"label"`
	CreatedAt time.Time `json:"created_at"`
}

// Issue reads the issue of number.
func (r reads) Issue(ctx context.Context, owner, repo string, number int) (*Issue, error) {
	return get[Issue](ctx, r.rest, issuePath(owner, repo, number, ""))
}

// Issues lists the issues and pull requests of the repository. state is open, closed or all, and an
// empty one is left to GitHub, which lists the open ones. An issue is listed when it has every one of
// labels. GitHub splits the filter at commas, so a label that holds one is an error.
func (r reads) Issues(ctx context.Context, owner, repo, state string, labels []string, opts ListOptions) ([]Issue, error) {
	query := url.Values{}
	if state != "" {
		query.Set("state", state)
	}

	for _, label := range labels {
		if strings.Contains(label, ",") {
			return nil, fmt.Errorf("github: the label %q holds a comma, which the labels filter cannot name", label)
		}
	}

	if len(labels) > 0 {
		query.Set("labels", strings.Join(labels, ","))
	}

	path := repoPath(owner, repo, "issues")
	if len(query) > 0 {
		path += "?" + query.Encode()
	}

	return list[Issue](ctx, r.rest, path, opts)
}

// IssueComments lists the comments of the issue or pull request of number.
func (r reads) IssueComments(ctx context.Context, owner, repo string, number int, opts ListOptions) ([]IssueComment, error) {
	return list[IssueComment](ctx, r.rest, issuePath(owner, repo, number, "/comments"), opts)
}

// IssueComment reads the comment of id, which is the id of a comment and not the number of an issue.
func (r reads) IssueComment(ctx context.Context, owner, repo string, id int64) (*IssueComment, error) {
	return get[IssueComment](ctx, r.rest, repoPath(owner, repo, "issues/comments/"+strconv.FormatInt(id, 10)))
}

// IssueEvents lists the events of the issue of number.
func (r reads) IssueEvents(ctx context.Context, owner, repo string, number int, opts ListOptions) ([]IssueEvent, error) {
	return list[IssueEvent](ctx, r.rest, issuePath(owner, repo, number, "/events"), opts)
}

// BlockedBy lists the issues that block the issue of number.
func (r reads) BlockedBy(ctx context.Context, owner, repo string, number int, opts ListOptions) ([]Issue, error) {
	return list[Issue](ctx, r.rest, issuePath(owner, repo, number, "/dependencies/blocked_by"), opts)
}

// SubIssues lists the sub-issues of the issue of number.
func (r reads) SubIssues(ctx context.Context, owner, repo string, number int, opts ListOptions) ([]Issue, error) {
	return list[Issue](ctx, r.rest, issuePath(owner, repo, number, "/sub_issues"), opts)
}

// ParentIssue reads the issue that the issue of number is a sub-issue of. The error matches
// ErrNotFound when there is none, and also when the issue cannot be seen.
func (r reads) ParentIssue(ctx context.Context, owner, repo string, number int) (*Issue, error) {
	return get[Issue](ctx, r.rest, issuePath(owner, repo, number, "/parent"))
}

// issuePath returns the path of the issue of number with suffix, which is already escaped, after it.
func issuePath(owner, repo string, number int, suffix string) string {
	return repoPath(owner, repo, "issues/"+strconv.Itoa(number)+suffix)
}
