package selfupdate

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/httpserver/health"
)

// loadStore is a Store whose Load returns rec and err; Update must not be called.
type loadStore struct {
	rec Record
	err error
}

func (s loadStore) Load(context.Context) (Record, error) { return s.rec, s.err }

func (loadStore) Update(context.Context, func(Record) (Record, error)) error {
	panic("Reporter must not update the store")
}

func TestReporterMissingFileIsIdle(t *testing.T) {
	t.Parallel()

	got := Reporter(NewFileStore(recordPath(t)), nil)(t.Context())

	if got.State != health.UpdateIdle || got.Error != "" {
		t.Errorf("status = %+v, want idle without error", got)
	}
}

func TestReporterMapsStatuses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		status Status
		want   health.UpdateState
	}{
		{StatusIdle, health.UpdateIdle},
		{StatusPending, health.UpdatePending},
		{StatusConfirmed, health.UpdateConfirmed},
		{StatusRolledBack, health.UpdateRolledBack},
	}

	for _, tt := range tests {
		t.Run(tt.status.String(), func(t *testing.T) {
			t.Parallel()

			got := Reporter(loadStore{rec: Record{Status: tt.status}}, nil)(t.Context())
			if got.State != tt.want || got.Error != "" {
				t.Errorf("status = %+v, want %q without error", got, tt.want)
			}
		})
	}
}

func TestUpdateStateOfAnUnknownStatusIsUnknown(t *testing.T) {
	t.Parallel()

	if got := updateState(Status("upgrading")); got != health.UpdateUnknown {
		t.Errorf("updateState(upgrading) = %q, want %q", got, health.UpdateUnknown)
	}
}

func TestReporterCopiesRecordFields(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	rec := Record{
		Status:       StatusRolledBack,
		FromVersion:  "v1.0.0",
		ToVersion:    "v1.1.0",
		Target:       "/usr/local/bin/tool",
		Backup:       "/usr/local/bin/tool.old",
		BootAttempts: 3,
		Reason:       "boot attempts exhausted",
		StartedAt:    started,
		UpdatedAt:    started.Add(time.Minute),
	}

	got := Reporter(loadStore{rec: rec}, nil)(t.Context())
	want := health.UpdateStatus{
		State:        health.UpdateRolledBack,
		FromVersion:  "v1.0.0",
		ToVersion:    "v1.1.0",
		BootAttempts: 3,
		Reason:       "boot attempts exhausted",
		StartedAt:    started,
		UpdatedAt:    started.Add(time.Minute),
	}

	if got != want {
		t.Errorf("status = %+v, want %+v", got, want)
	}
}

func TestReporterCorruptFileIsUnknown(t *testing.T) {
	t.Parallel()

	path := recordPath(t)
	writeRaw(t, path, "{not json")

	got := Reporter(NewFileStore(path), nil)(t.Context())

	if got.State != health.UpdateUnknown || got.Error == "" {
		t.Errorf("status = %+v, want unknown with an error", got)
	}
}

func TestReporterStoreErrorIsUnknown(t *testing.T) {
	t.Parallel()

	got := Reporter(loadStore{err: errors.New("disk on fire")}, nil)(t.Context())

	if got.State != health.UpdateUnknown || !strings.Contains(got.Error, "disk on fire") {
		t.Errorf("status = %+v, want unknown carrying the store error", got)
	}
}

func TestReporterDoneContextIsUnknown(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	got := Reporter(loadStore{rec: Record{Status: StatusPending}}, nil)(ctx)

	if got.State != health.UpdateUnknown || got.Error == "" {
		t.Errorf("status = %+v, want unknown with an error", got)
	}
}

func TestReporterCopiesReleaseInfo(t *testing.T) {
	t.Parallel()

	release := func(context.Context) (ReleaseInfo, error) {
		return ReleaseInfo{Channel: "stable", Watermark: "v1.2.0"}, nil
	}

	got := Reporter(loadStore{rec: Record{Status: StatusConfirmed}}, release)(t.Context())

	if got.State != health.UpdateConfirmed || got.Channel != "stable" || got.Watermark != "v1.2.0" || got.Error != "" {
		t.Errorf("status = %+v, want confirmed on stable at v1.2.0", got)
	}
}

func TestReporterReleaseErrorKeepsStatus(t *testing.T) {
	t.Parallel()

	release := func(context.Context) (ReleaseInfo, error) {
		return ReleaseInfo{Channel: "ignored"}, errors.New("no channel")
	}

	rec := Record{Status: StatusPending, ToVersion: "v1.1.0"}
	got := Reporter(loadStore{rec: rec}, release)(t.Context())

	if got.State != health.UpdatePending || got.ToVersion != "v1.1.0" {
		t.Errorf("status = %+v, want the pending record", got)
	}

	if !strings.Contains(got.Error, "no channel") || got.Channel != "" || got.Watermark != "" {
		t.Errorf("status = %+v, want the release error and no channel or watermark", got)
	}
}

// The status is served over HTTP, so a credential in a URL either error names must not be in it.
func TestReporterErrorsCarryNoURLCredentials(t *testing.T) {
	t.Parallel()

	failing := func(context.Context) (ReleaseInfo, error) { return ReleaseInfo{}, tokenURLError() }
	tests := []struct {
		name string
		got  health.UpdateStatus
		want string
	}{
		{
			"release", Reporter(loadStore{}, failing)(t.Context()),
			`selfupdate: release info: Get "https://assets.example/tool[redacted]": connection refused`,
		},
		{
			"store", Reporter(loadStore{err: tokenURLError()}, nil)(t.Context()),
			`Get "https://assets.example/tool[redacted]": connection refused`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if tt.got.Error != tt.want {
				t.Errorf("Error = %q, want %q", tt.got.Error, tt.want)
			}
		})
	}
}

// panicStore is a Store whose Load panics with value.
type panicStore struct {
	loadStore
	value any
}

func (s panicStore) Load(context.Context) (Record, error) { panic(s.value) }

// A panic of the store or of release is a failure the status reports, with no credential of a URL
// its value holds.
func TestReporterPanicsCarryNoURLCredentials(t *testing.T) {
	t.Parallel()

	values := []struct {
		name  string
		value any
		want  string
	}{
		{"error", tokenURLError(), `host: "selfupdate" panicked: Get "https://assets.example/tool[redacted]": connection refused`},
		{"string", tokenURLError().Error(), "*host.PanicError [redacted]"},
	}

	for _, tt := range values {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := Reporter(panicStore{value: tt.value}, nil)(t.Context())
			if want := (health.UpdateStatus{State: health.UpdateUnknown, Error: tt.want}); got != want {
				t.Errorf("store: status = %+v, want %+v", got, want)
			}

			release := func(context.Context) (ReleaseInfo, error) { panic(tt.value) }
			got = Reporter(loadStore{rec: Record{Status: StatusPending}}, release)(t.Context())
			want := health.UpdateStatus{State: health.UpdatePending, Error: "selfupdate: release info: " + tt.want}
			if got != want {
				t.Errorf("release: status = %+v, want %+v", got, want)
			}
		})
	}
}

// MarkFailed and Abandon take any text as the reason, the text of an error included. A string has no
// chain, so one that may hold a credential is withheld whole.
func TestReporterReasonCarriesNoURLCredentials(t *testing.T) {
	t.Parallel()

	rec := Record{Status: StatusRolledBack, Reason: "health check: " + tokenURLError().Error()}
	got := Reporter(loadStore{rec: rec}, nil)(t.Context()).Reason

	if want := "[redacted]"; got != want {
		t.Errorf("Reason = %q, want %q", got, want)
	}
}

func TestReporterNilReleaseReportsNoChannel(t *testing.T) {
	t.Parallel()

	got := Reporter(loadStore{rec: Record{Status: StatusPending}}, nil)(t.Context())

	if got.Channel != "" || got.Watermark != "" || got.Error != "" {
		t.Errorf("status = %+v, want no channel, watermark or error", got)
	}
}

func TestReporterLeavesStoreUntouched(t *testing.T) {
	t.Parallel()

	path := recordPath(t)
	store := NewFileStore(path)

	rec := Record{Status: StatusPending, FromVersion: "v1.0.0", ToVersion: "v1.1.0", BootAttempts: 1}
	if err := store.Update(t.Context(), put(rec)); err != nil {
		t.Fatal(err)
	}

	before := readRaw(t, path)

	infoBefore, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	got := Reporter(store, nil)(t.Context())
	if got.State != health.UpdatePending {
		t.Fatalf("status = %+v, want pending", got)
	}

	infoAfter, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if after := readRaw(t, path); after != before {
		t.Errorf("record changed:\n%s\nwant\n%s", after, before)
	}

	if !infoAfter.ModTime().Equal(infoBefore.ModTime()) {
		t.Errorf("mtime = %v, want %v", infoAfter.ModTime(), infoBefore.ModTime())
	}
}
