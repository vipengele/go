package telemetry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/redaction"
	"go.vipengele.org/daemon"
	"go.vipengele.org/host"
	telemetry "go.vipengele.org/telemetry/core"
)

// The telemetry log bridge is a downstream handler of the Redacting logger, so the exporter receives
// each record once redacted, and only the records written after Setup.
func TestSetupExportsLogRecordsRedactedAndOnlyThoseWrittenAfterSetup(t *testing.T) {
	const (
		headerSecret = "header-secret-value-1234"
		bearerSecret = "bearer-secret-token-5678"
	)

	logger, err := logging.New(logging.Options{
		Writer:    io.Discard,
		Redaction: redaction.NewRedaction().HTTP(),
	})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}

	logger.InfoContext(t.Context(), "written before setup")

	out := &lockedBuffer{}
	res, err := Setup(t.Context(), stdoutSettings(), logger,
		WithTelemetryOptions(telemetry.WithWriter(out)))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	logger.InfoContext(t.Context(), "calling upstream with Bearer "+bearerSecret,
		"Authorization", headerSecret)

	if err := res.Telemetry().Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	raw := out.Bytes()
	for _, secret := range []string{headerSecret, bearerSecret} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("exported output holds %q, want it redacted:\n%s", secret, raw)
		}
	}

	logs := decodeStdout(t, raw).logs
	var after string
	for _, body := range logs {
		if strings.Contains(body, "written before setup") {
			t.Errorf("record written before Setup was exported: %q", body)
		}
		if strings.Contains(body, "calling upstream") {
			after = body
		}
	}
	if after == "" {
		t.Fatalf("record written after Setup was not exported; logs = %q", logs)
	}
	if !strings.Contains(after, "[REDACTED:credential]") {
		t.Errorf("exported body = %q, want the redaction marker", after)
	}
	if !bytes.Contains(raw, []byte("[REDACTED:credential]")) {
		t.Errorf("exported output lacks the marker:\n%s", raw)
	}
}

// runFailing runs a Host whose member fails with err, under the Telemetry Setup builds with opts and
// logger, and returns everything the stdout exporter wrote.
func runFailing(t *testing.T, logger *logging.Logger, err error, opts ...Option) []byte {
	t.Helper()
	out := &lockedBuffer{}
	res, setupErr := Setup(t.Context(), stdoutSettings(), logger,
		append(opts, WithTelemetryOptions(telemetry.WithWriter(out)))...)
	if setupErr != nil {
		t.Fatalf("Setup: %v", setupErr)
	}
	h, newErr := host.New(host.Secondary(), host.WithLogger(logger))
	if newErr != nil {
		t.Fatalf("host.New: %v", newErr)
	}
	res.Use(h)
	h.Add(host.NewService("failing", func(context.Context) error { return err }))
	if runErr := h.Run(t.Context()); runErr == nil {
		t.Fatal("Run = nil, want the failing member's error")
	}
	return out.Bytes()
}

// failedSpan returns the span of the failing member that has the Error status.
func failedSpan(t *testing.T, raw []byte) stdoutSpan {
	t.Helper()
	for _, s := range decodeStdout(t, raw).spans {
		if s.attr(attrMember) == "failing" && s.Status.Code == "Error" {
			return s
		}
	}
	t.Fatalf("no span of the failing member has the Error status:\n%s", raw)
	return stdoutSpan{}
}

// spanLines returns the exported lines that are spans of the observer.
func spanLines(raw []byte) [][]byte {
	var lines [][]byte
	for line := range bytes.Lines(raw) {
		if bytes.HasPrefix(line, []byte(`{"Name":"daemon.`)) {
			lines = append(lines, line)
		}
	}
	return lines
}

// With WithRedaction given the logger's Redaction, the Error status description of a span is the
// error text redacted by it, with the URL credentials no rule of it names withheld, and no exported
// span, log record or metric holds the credentials.
func TestSpansCarryErrorTextRedactedByTheLoggerRedaction(t *testing.T) {
	const (
		bearerSecret = "bearer-secret-token-5678"
		querySecret  = "SECRET-access-token-9876"
	)
	red := redaction.NewRedaction().HTTP()
	logger, err := logging.New(logging.Options{Writer: io.Discard, Redaction: red})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}

	raw := runFailing(t, logger, fmt.Errorf("upstream rejected Bearer %s: %w", bearerSecret,
		&url.Error{Op: "Get", URL: "https://api.example/v1?access_token=" + querySecret, Err: errors.New("connection refused")}),
		WithRedaction(red))

	for _, secret := range []string{bearerSecret, querySecret} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("exported output holds %q:\n%s", secret, raw)
		}
	}
	s := failedSpan(t, raw)
	for _, want := range []string{"[REDACTED:credential]", `Get "https://api.example/v1[redacted]"`, "connection refused"} {
		if !strings.Contains(s.Status.Description, want) {
			t.Errorf("status description = %q, want it to hold %q", s.Status.Description, want)
		}
	}
	if got, _ := s.attr(attrErrType).(string); got != "*url.Error" {
		t.Errorf("%s = %v, want *url.Error", attrErrType, s.attr(attrErrType))
	}
}

// Without WithRedaction a span carries the Error status and the type of a failure, never its text:
// nothing redacts it.
func TestSpansCarryNoErrorTextWithoutRedaction(t *testing.T) {
	const marker = "connection refused by upstream"

	logger, err := logging.New(logging.Options{Writer: io.Discard, Redaction: redaction.NewRedaction().HTTP()})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	raw := runFailing(t, logger, &url.Error{Op: "Get", URL: "https://api.example/v1", Err: errors.New(marker)})

	for _, line := range spanLines(raw) {
		if bytes.Contains(line, []byte(marker)) || bytes.Contains(line, []byte("api.example")) {
			t.Errorf("exported span holds error text:\n%s", line)
		}
	}
	s := failedSpan(t, raw)
	if s.Status.Description != "" {
		t.Errorf("status description = %q, want none", s.Status.Description)
	}
	if got, _ := s.attr(attrErrType).(string); got != "*url.Error" {
		t.Errorf("%s = %v, want *url.Error", attrErrType, s.attr(attrErrType))
	}
}

// The zero Redaction redacts nothing, so WithRedaction given it exports the error text as written.
func TestWithZeroRedactionExportsErrorTextAsWritten(t *testing.T) {
	const text = "Authorization: Bearer token-left-as-written"

	raw := runFailing(t, logging.Discard(), errors.New(text), WithRedaction(redaction.NewRedaction()))

	if got := failedSpan(t, raw).Status.Description; !strings.HasSuffix(got, ": "+text) {
		t.Errorf("status description = %q, want the Host's error ending in %q", got, text)
	}
}

// A record a library writes through logging.Default reaches the exporter, redacted by the logger's
// Redaction, when slog.Default writes through the logger's handler.
func TestSetupExportsDefaultLoggerRecordsWhenSlogDefaultIsTheLoggerHandler(t *testing.T) {
	const headerSecret = "header-secret-value-1234"

	logger, err := logging.New(logging.Options{
		Writer:    io.Discard,
		Redaction: redaction.NewRedaction().HTTP(),
	})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}

	out := &lockedBuffer{}
	res, err := Setup(t.Context(), stdoutSettings(), logger,
		WithTelemetryOptions(telemetry.WithWriter(out)))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	previous := slog.Default()
	slog.SetDefault(slog.New(logger.Handler()))
	t.Cleanup(func() { slog.SetDefault(previous) })

	logging.Default().InfoContext(t.Context(), "library record", "Authorization", headerSecret)

	if err := res.Telemetry().Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	raw := out.Bytes()
	if bytes.Contains(raw, []byte(headerSecret)) {
		t.Errorf("exported output holds %q, want it redacted:\n%s", headerSecret, raw)
	}
	var found bool
	for _, body := range decodeStdout(t, raw).logs {
		if strings.Contains(body, "library record") {
			found = true
		}
	}
	if !found {
		t.Errorf("record written through logging.Default was not exported:\n%s", raw)
	}
	if !bytes.Contains(raw, []byte("[REDACTED")) {
		t.Errorf("exported output lacks the redaction marker:\n%s", raw)
	}
}

// failingConfirm is an UpdateGuard whose Confirm fails with err.
type failingConfirm struct{ err error }

func (failingConfirm) Boot(context.Context) (bool, error) { return false, nil }
func (g failingConfirm) Confirm(context.Context) error    { return g.err }

// The log record a companion of daemon writes for a failure carries the error text under "err", with
// the query of a URL in it withheld, so the HTTP preset alone, with no Pattern rule, keeps a
// query token off the collector.
func TestExportedLogsCarryNoURLQueryCredentialWithoutAPatternRule(t *testing.T) {
	const secret = "SECRET-access-token-9876"

	logger, err := logging.New(logging.Options{Writer: io.Discard, Redaction: redaction.NewRedaction().HTTP()})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	out := &lockedBuffer{}
	res, err := Setup(t.Context(), stdoutSettings(), logger, WithTelemetryOptions(telemetry.WithWriter(out)))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	h, err := host.New(host.Secondary(), host.WithLogger(logger))
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	res.Use(h)
	daemon.UseUpdateGuard(h, failingConfirm{&url.Error{Op: "Get", URL: "https://api.example/v1?access_token=" + secret,
		Err: errors.New("connection refused")}})
	// With companions alone the Host stops as soon as it is ready, which still confirms the update.
	if err := h.Run(t.Context()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	raw := out.Bytes()

	if bytes.Contains(raw, []byte(secret)) {
		t.Errorf("exported output holds %q:\n%s", secret, raw)
	}
	var found bool
	for _, body := range decodeStdout(t, raw).logs {
		if strings.Contains(body, "update confirm failed") {
			found = true
		}
	}
	if !found {
		t.Errorf("the failure record was not exported:\n%s", raw)
	}
	if !bytes.Contains(raw, []byte(`https://api.example/v1`)) {
		t.Errorf("exported output lacks the stripped URL, so the error text was not exported:\n%s", raw)
	}
}

// The error Run returns holds the URL credentials of a member's failure, so the record a tool logs it in
// has them withheld by the logger's HTTP Policy, in the written line and in what is exported.
func TestTheErrorOfRunIsLoggedAndExportedWithNoURLCredential(t *testing.T) {
	const secret = "SECRET-access-token-9876"

	var written bytes.Buffer
	logger, err := logging.New(logging.Options{Writer: &written, Redaction: redaction.NewRedaction().HTTP()})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	out := &lockedBuffer{}
	res, err := Setup(t.Context(), stdoutSettings(), logger, WithTelemetryOptions(telemetry.WithWriter(out)))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	h, err := host.New(host.Secondary(), host.WithLogger(logger))
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	h.Add(host.NewService("failing", func(context.Context) error {
		return &url.Error{Op: "Get", URL: "https://h/p?access_token=" + secret, Err: errors.New("connection refused")}
	}))
	runErr := h.Run(t.Context())
	if runErr == nil || !strings.Contains(runErr.Error(), secret) {
		t.Fatalf("Run = %v, want an error that holds the credential", runErr)
	}
	logger.ErrorContext(t.Context(), "daemon ended", "err", runErr)
	if err := res.Telemetry().Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	for where, raw := range map[string][]byte{"written": written.Bytes(), "exported": out.Bytes()} {
		if bytes.Contains(raw, []byte(secret)) || !bytes.Contains(raw, []byte("connection refused")) {
			t.Errorf("%s output holds the credential or lacks the cause:\n%s", where, raw)
		}
	}
}
