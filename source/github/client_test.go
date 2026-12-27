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
}

func TestAnEmptyUserAgentIsAnError(t *testing.T) {
	if _, err := NewReadClient("", ""); err == nil {
		t.Error("NewReadClient() built a client without a user agent")
	}

	if _, err := NewClient("", Token("")); err == nil {
		t.Error("NewClient() built a client without a user agent")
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

func TestANonEmptyTokenIsRefusedWithoutBeingQuoted(t *testing.T) {
	_, readErr := NewReadClient("tool", secret)
	_, writeErr := NewClient("tool", Token(secret))

	for _, err := range []error{readErr, writeErr} {
		if err == nil {
			t.Fatal("a client was built with a token")
		}

		if strings.Contains(err.Error(), secret) {
			t.Errorf("the error quotes the token: %v", err)
		}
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

// Each write is listed here, so that none reaches a ReadClient or a Client unnoticed.
func TestOnlyAClientHasTheWrites(t *testing.T) {
	want := []string{}

	readClient := methodNames(&ReadClient{})

	if got := methodNames(&writes{}); !slices.Equal(got, want) {
		t.Errorf("the methods of writes are %v, want %v", got, want)
	}

	beyondReads := slices.DeleteFunc(methodNames(&Client{}), func(name string) bool {
		return slices.Contains(readClient, name)
	})
	if !slices.Equal(beyondReads, want) {
		t.Errorf("the methods only Client has are %v, want %v", beyondReads, want)
	}

	for _, name := range want {
		if slices.Contains(readClient, name) {
			t.Errorf("ReadClient has the write %s", name)
		}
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
