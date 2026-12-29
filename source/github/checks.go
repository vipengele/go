package github

import (
	"context"
	"encoding/json"
	"net/url"
)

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

// CheckRuns lists the latest check runs of the commit sha names.
func (r reads) CheckRuns(ctx context.Context, owner, repo, sha string, opts ListOptions) ([]CheckRun, error) {
	path := repoPath(owner, repo, "commits/"+url.PathEscape(sha)+"/check-runs?filter=latest")

	return listWrapped[CheckRun](ctx, r.rest, path, "check_runs", opts)
}
