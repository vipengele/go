package logging

import (
	"io"
	"log/slog"
	"testing"
)

func TestDefaultFormatReadsTheFormatOfALoggerInstalledAsTheDefault(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })

	l, err := New(Options{Format: FormatJSON, Writer: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	for name, h := range map[string]slog.Handler{"Handler": l.Handler(), "With": l.With("a", 1).Handler()} {
		slog.SetDefault(slog.New(h))
		if got := defaultFormat(); got != FormatJSON {
			t.Errorf("%s: defaultFormat() = %v, want %v", name, got, FormatJSON)
		}
	}
}
