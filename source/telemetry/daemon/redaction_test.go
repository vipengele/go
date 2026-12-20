package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/redaction"
	"go.vipengele.org/daemon"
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

// runFailing runs a daemon whose Runner fails with err under the Telemetry Setup builds with opts
// and logger, and returns everything the stdout exporter wrote.
func runFailing(t *testing.T, logger *logging.Logger, err error, opts ...Option) []byte {
	t.Helper()
	out := &lockedBuffer{}
	res, setupErr := Setup(t.Context(), stdoutSettings(), logger,
		append(opts, WithTelemetryOptions(telemetry.WithWriter(out)))...)
	if setupErr != nil {
		t.Fatalf("Setup: %v", setupErr)
	}
	failing := daemon.Func("failing", func(context.Context) error { return err })
	sup, newErr := daemon.New(append(res.Runners(), failing), append(res.Options(), daemon.WithLogger(logger))...)
	if newErr != nil {
		t.Fatalf("daemon.New: %v", newErr)
	}
	if runErr := sup.Run(t.Context()); runErr == nil {
		t.Fatal("Run = nil, want the failing Runner's error")
	}
	return out.Bytes()
}

// failedSpan returns the span of the failing Runner that has the Error status.
func failedSpan(t *testing.T, raw []byte) stdoutSpan {
	t.Helper()
	for _, s := range decodeStdout(t, raw).spans {
		if s.attr(attrRunner) == "failing" && s.Status.Code == "Error" {
			return s
		}
	}
	t.Fatalf("no span of the failing Runner has the Error status:\n%s", raw)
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

// queryTokenRedaction redacts HTTP credentials and an access_token query parameter, which Keys
// never matches inside a string.
func queryTokenRedaction() redaction.Redaction {
	return redaction.NewRedaction().HTTP().Pattern("query-token", regexp.MustCompile(`access_token=[^&\s"]+`), nil)
}

// With WithRedaction given the logger's Redaction, the Error status description of a span is the
// error text redacted by it, and no exported span, log record or metric holds the credentials.
func TestSpansCarryErrorTextRedactedByTheLoggerRedaction(t *testing.T) {
	const (
		bearerSecret = "bearer-secret-token-5678"
		querySecret  = "SECRET-access-token-9876"
	)
	red := queryTokenRedaction()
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
	for _, want := range []string{"[REDACTED:credential]", "[REDACTED:query-token]", "connection refused"} {
		if !strings.Contains(s.Status.Description, want) {
			t.Errorf("status description = %q, want it to hold %q", s.Status.Description, want)
		}
	}
	if got, _ := s.attr(attrErrType).(string); got != "*url.Error" {
		t.Errorf("%s = %v, want *url.Error", attrErrType, s.attr(attrErrType))
	}
}

// Without WithRedaction a span carries the Error status and the type of a failure, never its text:
// nothing redacts it, and only the log record of the Supervisor is redacted.
func TestSpansCarryNoErrorTextWithoutRedaction(t *testing.T) {
	const marker = "connection refused by upstream"

	logger, err := logging.New(logging.Options{Writer: io.Discard, Redaction: queryTokenRedaction()})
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
		t.Errorf("status description = %q, want the Supervisor's error ending in %q", got, text)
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

// The log record of a Runner's failure carries the error text the Supervisor logs under "err"; a
// Pattern rule of the logger keeps the credential in it off the collector.
func TestExportedLogsCarryNoCredentialThePatternRedacts(t *testing.T) {
	const secret = "SECRET-access-token-9876"

	out := &lockedBuffer{}
	logger, err := logging.New(logging.Options{
		Writer: io.Discard,
		Redaction: redaction.NewRedaction().HTTP().Pattern("query-token",
			regexp.MustCompile(`access_token=[^&\s"]+`), nil),
	})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	res, err := Setup(t.Context(), stdoutSettings(), logger,
		WithTelemetryOptions(telemetry.WithWriter(out)))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	failing := daemon.Func("failing", func(context.Context) error {
		return &url.Error{Op: "Get", URL: "https://api.example/v1?access_token=" + secret, Err: errors.New("connection refused")}
	})
	sup, err := daemon.New(append(res.Runners(), failing),
		append(res.Options(), daemon.WithLogger(logger))...)
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	if err := sup.Run(t.Context()); err == nil {
		t.Fatal("Run = nil, want the failing Runner's error")
	}

	raw := out.Bytes()
	if bytes.Contains(raw, []byte(secret)) {
		t.Errorf("exported output holds %q:\n%s", secret, raw)
	}
	if !bytes.Contains(raw, []byte("[REDACTED:query-token]")) {
		t.Errorf("exported output lacks the query-token marker, so the failure record was not exported:\n%s", raw)
	}
}
