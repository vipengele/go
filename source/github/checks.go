package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"go.vipengele.org/github/internal/rest"
)

// maxCheckSuites is the number of check suites of a ref that GitHub lists check runs of: the most
// recent ones. It leaves out the runs of older suites without saying so.
const maxCheckSuites = 1000

// A CheckRun is a check run of a commit. Conclusion is empty until the run completes. AppSlug names
// the App that made the run and SuiteID the check suite it is in; each is zero when GitHub gives none.
type CheckRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	URL        string `json:"html_url"`
	DetailsURL string `json:"details_url"`
	AppSlug    string `json:"-"`
	SuiteID    int64  `json:"-"`
}

// UnmarshalJSON decodes a check run as the REST API answers it, which holds the App and the suite as
// objects.
func (c *CheckRun) UnmarshalJSON(data []byte) error {
	type fields CheckRun

	var answer struct {
		fields
		App struct {
			Slug string `json:"slug"`
		} `json:"app"`
		CheckSuite struct {
			ID int64 `json:"id"`
		} `json:"check_suite"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return err
	}

	*c = CheckRun(answer.fields)
	c.AppSlug = answer.App.Slug
	c.SuiteID = answer.CheckSuite.ID

	return nil
}

// CheckRuns lists the latest check runs of the commit sha names. GitHub lists the runs of the 1000
// most recent check suites only, so after the runs one more request reads how many suites the commit
// has. A count of 1000 or more is an *IncompleteListError with that Limit: the list may be cut. An
// answer with no count is an error too.
func (r reads) CheckRuns(ctx context.Context, owner, repo, sha string, opts ListOptions) ([]CheckRun, error) {
	commit := repoPath(owner, repo, "commits/"+url.PathEscape(sha))
	request := rest.Request{Method: http.MethodGet, Path: commit + "/check-runs?filter=latest"}
	suites := rest.Cap{Limit: maxCheckSuites, Of: commit + "/check-suites"}

	return rest.ListWrappedCapped[CheckRun](ctx, r.rest, request, "check_runs", suites, opts)
}
