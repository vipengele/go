package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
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
		Redaction: logging.NewRedaction().HTTP(),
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

// A span carries the Error status and the type of a failure, never its text: the text of an error
// can hold a credential, and only the log record of the Supervisor is redacted.
func TestSpansCarryNoErrorText(t *testing.T) {
	const secret = "SECRET-access-token-9876"

	out := &lockedBuffer{}
	logger, err := logging.New(logging.Options{Writer: io.Discard, Redaction: logging.NewRedaction().HTTP()})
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
	sup, err := daemon.New(append([]daemon.Runner{failing}, res.Runners()...),
		append(res.Options(), daemon.WithLogger(logger))...)
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	if err := sup.Run(t.Context()); err == nil {
		t.Fatal("Run = nil, want the failing Runner's error")
	}

	// The log record of the failure is the logger's to redact; the spans are the observer's.
	raw := out.Bytes()
	for line := range bytes.Lines(raw) {
		if bytes.HasPrefix(line, []byte(`{"Name":"daemon.`)) && bytes.Contains(line, []byte(secret)) {
			t.Errorf("exported span holds %q:\n%s", secret, line)
		}
	}
	var failed bool
	for _, s := range decodeStdout(t, raw).spans {
		if s.attr(attrRunner) == "failing" && s.Status.Code == "Error" {
			failed = true
			if got, _ := s.attr(attrErrType).(string); got == "" {
				t.Errorf("%s = %v, want the type of the error", attrErrType, s.attr(attrErrType))
			}
		}
	}
	if !failed {
		t.Errorf("no span of the failing Runner has the Error status:\n%s", raw)
	}
}

// A record a library writes through logging.Default reaches the exporter, redacted by the logger's
// Redaction, when slog.Default writes through the logger's handler.
func TestSetupExportsDefaultLoggerRecordsWhenSlogDefaultIsTheLoggerHandler(t *testing.T) {
	const headerSecret = "header-secret-value-1234"

	logger, err := logging.New(logging.Options{
		Writer:    io.Discard,
		Redaction: logging.NewRedaction().HTTP(),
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
		Redaction: logging.NewRedaction().HTTP().Pattern("query-token",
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
