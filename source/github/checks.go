package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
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
// has. A count of 1000 or more is an error: the list may be cut. So is an answer with no count.
func (r reads) CheckRuns(ctx context.Context, owner, repo, sha string, opts ListOptions) ([]CheckRun, error) {
	commit := "commits/" + url.PathEscape(sha)
	path := repoPath(owner, repo, commit+"/check-runs?filter=latest")

	runs, err := listWrapped[CheckRun](ctx, r.rest, path, "check_runs", opts)
	if err != nil {
		return nil, err
	}

	suitesPath := repoPath(owner, repo, commit+"/check-suites?per_page=1")

	suites, err := get[struct {
		TotalCount *int `json:"total_count"`
	}](ctx, r.rest, suitesPath)
	if err != nil {
		return nil, err
	}

	if suites.TotalCount == nil {
		return nil, fmt.Errorf("github: get %s: the answer holds no total_count, so the list of check runs may be cut", suitesPath)
	}

	if *suites.TotalCount >= maxCheckSuites {
		return nil, fmt.Errorf("github: list %s: GitHub lists the runs of %d check suites at most, so the list may be cut", path, maxCheckSuites)
	}

	return runs, nil
}
