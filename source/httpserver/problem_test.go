package httpserver

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.vipengele.org/commons/securityctx"
)

func problemRecord(t *testing.T, rej *Rejection, requestID string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/orders/7", nil)
	if requestID != "" {
		r.Header.Set("X-Request-Id", requestID)
	}
	rec := httptest.NewRecorder()
	ctx := withErrorChain(newErrorChain([]ErrorHandler{ProblemDetails()}, nil))
	ctx(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { Reject(w, r, rej) })).ServeHTTP(rec, r)
	return rec
}

func TestProblemDetailsBody(t *testing.T) {
	rej := &Rejection{Status: http.StatusNotFound, Code: "order_not_found", Message: "no such order", Err: errors.New("sql: secret cause")}
	rec := problemRecord(t, rej, "req-1")

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if v := rec.Header().Get("X-Content-Type-Options"); v != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", v)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body: %v", err)
	}
	want := map[string]any{
		"type": "about:blank", "title": "Not Found", "status": float64(404),
		"detail": "no such order", "instance": "/orders/7", "code": "order_not_found", "request_id": "req-1",
	}
	if len(got) != len(want) {
		t.Errorf("body = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	if strings.Contains(rec.Body.String(), "secret cause") {
		t.Errorf("body %q carries the cause", rec.Body)
	}
}

func TestProblemDetailsOmitsRequestIDWhenAbsent(t *testing.T) {
	rec := problemRecord(t, &Rejection{Status: http.StatusBadRequest, Code: CodeBadRequest, Message: "bad"}, "")
	if strings.Contains(rec.Body.String(), "request_id") {
		t.Errorf("body %q carries request_id", rec.Body)
	}
}

func TestProblemDetailsWritesFieldErrorsWithEveryMember(t *testing.T) {
	rec := problemRecord(t, &Rejection{Status: http.StatusBadRequest, Code: CodeBadRequest, Message: "bad", Errors: []FieldError{
		{In: "query", Path: "limit", Message: "not a number"},
		{In: "body"},
	}}, "")

	want := `"errors":[{"in":"query","path":"limit","message":"not a number"},{"in":"body","path":"","message":""}]`
	if !strings.Contains(rec.Body.String(), want) {
		t.Errorf("body %q, want it to carry %s", rec.Body, want)
	}
}

func TestProblemDetailsOmitsErrorsWhenThereAreNone(t *testing.T) {
	for _, fields := range [][]FieldError{nil, {}} {
		rec := problemRecord(t, &Rejection{Status: http.StatusBadRequest, Code: CodeBadRequest, Message: "bad", Errors: fields}, "")
		if strings.Contains(rec.Body.String(), `"errors"`) {
			t.Errorf("body %q carries errors", rec.Body)
		}
	}
}

func TestProblemDetailsAnswersABearer401WithItsChallenge(t *testing.T) {
	srv := mustBuild(t, New(builderHandler()).BearerTokenFunc(func() string { return "s3cret" }, securityctx.User("alice")).ErrorHandler(ProblemDetails()))
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Host = "127.0.0.1"
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, r)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if rec.Header().Get("WWW-Authenticate") == "" {
		t.Error("WWW-Authenticate is missing")
	}
	var got problemBody
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body: %v", err)
	}
	if got.Status != 401 || got.Title != "Unauthorized" || got.Code != string(CodeUnauthenticated) || got.Instance != "/x" {
		t.Errorf("body = %+v", got)
	}
}

func TestProblemDetailsAnswersAnUnanswerableStatusAs500(t *testing.T) {
	for _, status := range []int{0, 600} {
		rec := problemRecord(t, &Rejection{Status: status, Code: CodeBadRequest, Message: "odd"}, "")

		if rec.Code != http.StatusInternalServerError {
			t.Errorf("status %d: response status = %d, want 500", status, rec.Code)
		}
		var got problemBody
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("status %d: body: %v", status, err)
		}
		if got.Status != 500 || got.Title != "Internal Server Error" {
			t.Errorf("status %d: body = %+v", status, got)
		}
	}
}

func TestProblemDetailsSetsTheAnsweredStatusOnItsResponse(t *testing.T) {
	for status, want := range map[int]int{http.StatusConflict: http.StatusConflict, 0: http.StatusInternalServerError, 600: http.StatusInternalServerError} {
		var resp Response
		ProblemDetails().Handle(httptest.NewRequest(http.MethodGet, "/x", nil), &Rejection{Status: status, Code: "c"}, &resp)
		if resp.status != want {
			t.Errorf("rejection status %d: response status = %d, want %d", status, resp.status, want)
		}
	}
}
