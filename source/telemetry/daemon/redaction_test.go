package daemon

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"go.vipengele.org/commons/logging"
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
