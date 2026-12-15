package logging_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
)

func ExampleNew() {
	var out strings.Builder
	logger, err := logging.New(logging.Options{
		Format:    logging.FormatJSON,
		Writer:    &out,
		Redaction: logging.Redaction{Prefixes: []string{"ghp_"}},
	})
	if err != nil {
		fmt.Println(err)
		return
	}

	// A record carries its time, so only the redacted attributes are printed.
	logger.Info("cloning", "token", "ghp_abc123", "Authorization", "Bearer abc123")
	var rec map[string]any
	if err := json.Unmarshal([]byte(out.String()), &rec); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(rec["token"], rec["Authorization"])

	// Text written to the writer directly is redacted too.
	out.Reset()
	if _, err := fmt.Fprintln(logger.Writer(), `{"msg":"raw","Cookie":"session=abc"}`); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(out.String())
	// Output:
	// ghp_[REDACTED] [REDACTED]
	// {"msg":"raw","Cookie":"[REDACTED]"}
}

func ExampleLogger_AddDownstream() {
	logger := logging.Discard()

	// A handler added after the logger is built, such as a log exporter, receives each record
	// redacted.
	exporter := logtest.New()
	logger.AddDownstream(exporter)
	logger.Info("request sent", "Authorization", "Bearer abc123")

	for _, r := range exporter.Records() {
		fmt.Println(r.Message, r.Attrs["Authorization"])
	}
	// Output:
	// request sent [REDACTED]
}

func ExampleWrap() {
	exporter := logtest.New()
	logger := logging.Wrap(exporter, logging.HandlerOptions{})
	logger.Warn("retrying", slog.Group("http", "Cookie", "session=abc"))

	fmt.Println(exporter.Records()[0].Attrs["http.Cookie"])
	// Output:
	// [REDACTED]
}
