package logging_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	"go.vipengele.org/commons/redaction"
)

func ExampleNew() {
	var out strings.Builder
	logger, err := logging.New(logging.Options{
		Format:    logging.FormatJSON,
		Writer:    &out,
		Redaction: redaction.NewRedaction().HTTP().Prefixes("ghp_"),
	})
	if err != nil {
		fmt.Println(err)
		return
	}

	// A record carries its time, so only the redacted attributes are printed.
	logger.InfoContext(context.Background(), "cloning", "token", "ghp_abc123", "Authorization", "Bearer abc123")
	var rec map[string]any
	if err := json.Unmarshal([]byte(out.String()), &rec); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(rec["token"], rec["Authorization"])

	// Raw output is redacted by the same rules, through a writer of its own.
	out.Reset()
	raw := logger.RedactingWriter(&out)
	if _, err := fmt.Fprintln(raw, `{"msg":"raw","Cookie":"session=abc"}`); err != nil {
		fmt.Println(err)
		return
	}
	if err := raw.Close(); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(out.String())
	// Output:
	// ghp_[REDACTED] [REDACTED:credential]
	// {"msg":"raw","Cookie":"[REDACTED:credential]"}
}

func ExampleLogger_AddDownstream() {
	logger := logging.Wrap(slog.DiscardHandler, logging.HandlerOptions{Redaction: redaction.NewRedaction().HTTP()})

	// A handler added after the logger is built, such as a log exporter, receives each record
	// redacted.
	exporter := logtest.New()
	logger.AddDownstream(exporter)
	logger.InfoContext(context.Background(), "request sent", "Authorization", "Bearer abc123")

	for _, r := range exporter.Records() {
		fmt.Println(r.Message, r.Attrs["Authorization"])
	}
	// Output:
	// request sent [REDACTED:credential]
}

func ExampleWrap() {
	exporter := logtest.New()
	logger := logging.Wrap(exporter, logging.HandlerOptions{Redaction: redaction.NewRedaction().HTTP()})
	logger.WarnContext(context.Background(), "retrying", slog.Group("http", "Cookie", "session=abc"))

	fmt.Println(exporter.Records()[0].Attrs["http.Cookie"])
	// Output:
	// [REDACTED:credential]
}

func ExampleLogger_InfoContext() {
	exporter := logtest.New()
	logger := logging.Wrap(exporter, logging.HandlerOptions{Redaction: redaction.NewRedaction().HTTP()})

	// A record written under an execution context carries its ID, chain, entry point and
	// properties, redacted by the same rules as the record's own attributes.
	_ = execctx.ExecuteUnitOfWork(context.Background(), func(ctx context.Context) error {
		execctx.NewKey[string]("tenant").Set(ctx, "acme")
		execctx.NewKey[string]("Authorization").Set(ctx, "Bearer abc123")
		logger.InfoContext(ctx, "request served")

		a := exporter.Records()[0].Attrs
		fmt.Println(a["execution_context.id"] == execctx.ID(ctx), a["tenant"], a["Authorization"])
		return nil
	})
	// Output:
	// true acme [REDACTED:credential]
}
