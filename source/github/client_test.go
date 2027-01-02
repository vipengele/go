package github

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.vipengele.org/httpclient"
)

const secret = "ghp_secretvalue"

type recordingCredential struct {
	apiURL string
	err    error
}

func (c *recordingCredential) Filter(apiURL string) (httpclient.Filter, error) {
	c.apiURL = apiURL

	return nil, c.err
}

func TestBothClientTypesBuildWithDefaults(t *testing.T) {
	if c, err := NewReadClient("tool", ""); err != nil || c == nil {
		t.Errorf("NewReadClient() = %v, %v", c, err)
	}

	if c, err := NewClient("tool", Token("")); err != nil || c == nil {
		t.Errorf("NewClient() = %v, %v", c, err)
	}

	if c, err := NewReadClient("tool", secret); err != nil || c == nil {
		t.Errorf("NewReadClient() with a token = %v, %v", c, err)
	}

	if c, err := NewClient("tool", Token(secret)); err != nil || c == nil {
		t.Errorf("NewClient() with a token = %v, %v", c, err)
	}
}

func TestAnEmptyUserAgentIsAnError(t *testing.T) {
	if _, err := NewReadClient("", ""); err == nil {
		t.Error("NewReadClient() built a client without a user agent")
	}

	if _, err := NewClient("", Token("")); err == nil {
		t.Error("NewClient() built a client without a user agent")
	}
}

func TestATimeoutOfNothingIsAnError(t *testing.T) {
	if _, err := NewReadClient("tool", "", WithTimeout(0)); err == nil {
		t.Error("NewReadClient() built a client with a timeout of zero")
	}
}

func TestANilCredentialIsAnError(t *testing.T) {
	if _, err := NewClient("tool", nil); err == nil {
		t.Error("NewClient() built a client with a nil credential")
	}
}

func TestTheEmptyTokenHasNoFilter(t *testing.T) {
	filter, err := Token("").Filter("https://api.github.com")
	if filter != nil || err != nil {
		t.Errorf("Filter() = %v, %v, want nil, nil", filter, err)
	}
}

func TestACredentialReceivesTheAPIURL(t *testing.T) {
	for want, opts := range map[string][]Option{
		"https://api.github.com":            nil,
		"https://github.example.com/api/v3": {WithAPIURL("https://github.example.com/api/v3/")},
	} {
		credential := &recordingCredential{}
		if _, err := NewClient("tool", credential, opts...); err != nil {
			t.Fatal(err)
		}

		if credential.apiURL != want {
			t.Errorf("Filter() received %q, want %q", credential.apiURL, want)
		}
	}
}

func TestTheErrorOfACredentialIsReturned(t *testing.T) {
	want := errors.New("cannot serve this API URL")

	if _, err := NewClient("tool", &recordingCredential{err: want}); !errors.Is(err, want) {
		t.Errorf("NewClient() error = %v, want %v", err, want)
	}
}

func TestATokenIsNeverWritten(t *testing.T) {
	token := Token(secret)
	holder := struct {
		Token   Token
		Pointer *Token
	}{token, &token}

	var out bytes.Buffer

	for _, value := range []any{token, &token, holder, &holder} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			fmt.Fprintf(&out, verb+"\n", value)
		}

		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}

		out.Write(encoded)
		slog.New(slog.NewTextHandler(&out, nil)).Info("m", "v", value)
		slog.New(slog.NewJSONHandler(&out, nil)).Info("m", "v", value)
	}

	got := out.String()
	for _, leak := range []string{secret, fmt.Sprintf("%x", secret)} {
		if strings.Contains(got, leak) {
			t.Errorf("the output holds %q:\n%s", leak, got)
		}
	}

	if !strings.Contains(got, redacted) {
		t.Errorf("the output holds no placeholder:\n%s", got)
	}
}

// Each method is listed here as a read or a write, so that no write reaches a ReadClient unnoticed.
func TestOnlyAClientHasTheWrites(t *testing.T) {
	reading, writing := []string{
		"BlockedBy", "CheckRuns", "CombinedStatus", "CommitStatuses", "Download", "FileContent", "InstallationRepositories", "Issue",
		"IssueComment", "IssueComments", "IssueEvents", "Issues", "Labels", "LatestRelease", "LatestReleaseTag",
		"ParentIssue", "Permission", "PullRequest", "PullRequestFiles", "PullRequestStack", "Query", "QueryPages",
		"ReleaseByTag", "ReleasePages", "Releases", "ReviewComments", "ReviewThreads", "Reviews", "SubIssues",
		"Viewer", "WorkflowRun", "WorkflowRuns",
	}, []string{
		"AddLabels", "CreateCommitStatus", "CreateFileComment", "CreateIssueComment", "CreateLabel", "CreateReview",
		"DeleteLabel", "DeleteReviewComment", "DispatchWorkflow", "RemoveLabel", "ReplyToReviewComment",
		"UpdateIssue", "UpdateIssueComment", "UpdateLabel",
	}

	if got := methodNames(&ReadClient{}); !slices.Equal(got, reading) {
		t.Errorf("the methods of ReadClient are %v, want the reads %v", got, reading)
	}

	if got, want := methodNames(&Client{}), slices.Sorted(slices.Values(append(writing, reading...))); !slices.Equal(got, want) {
		t.Errorf("the methods of Client are %v, want the reads and the writes %v", got, want)
	}
}

func methodNames(v any) []string {
	t := reflect.TypeOf(v)
	names := make([]string, 0, t.NumMethod())

	for i := range t.NumMethod() {
		names = append(names, t.Method(i).Name)
	}

	return names
}
