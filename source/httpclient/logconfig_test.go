package httpclient

import (
	"testing"

	"go.vipengele.org/commons/logging"
)

func TestLogOptions(t *testing.T) {
	t.Parallel()

	logger := logging.Discard()
	all := LogConfig{RequestHeaders: true, RequestBody: true, ResponseHeaders: true, ResponseBody: true, MaxBodyBytes: 8}
	off := LogConfig{MaxBodyBytes: 64 << 10}

	for name, tc := range map[string]struct {
		opts []Option
		want LogConfig
	}{
		"default": {nil, off},
		"config":  {[]Option{WithLogConfig(all)}, all},
		"builder": {[]Option{WithLogging(func(b *LogBuilder) {
			b.RequestHeaders().RequestBody().ResponseHeaders().ResponseBody().MaxBodyBytes(8)
		})}, all},
		"last config wins":  {[]Option{WithLogging(func(b *LogBuilder) { b.RequestBody() }), WithLogConfig(LogConfig{})}, off},
		"last builder wins": {[]Option{WithLogConfig(all), WithLogging(func(*LogBuilder) {})}, off},
		"no cap":            {[]Option{WithLogConfig(LogConfig{MaxBodyBytes: -5})}, LogConfig{MaxBodyBytes: unlimited}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, err := New(append(tc.opts, WithEngine(okEngine()))...)
			if err != nil {
				t.Fatal(err)
			}

			if c.logConfig != tc.want {
				t.Fatalf("logConfig = %+v, want %+v", c.logConfig, tc.want)
			}

			derived, err := c.With()
			if err != nil {
				t.Fatal(err)
			}

			if derived.logConfig != tc.want {
				t.Fatalf("derived logConfig = %+v, want %+v", derived.logConfig, tc.want)
			}
		})
	}

	t.Run("logger", func(t *testing.T) {
		t.Parallel()

		c, err := New(WithEngine(okEngine()))
		if err != nil || c.logger == nil {
			t.Fatalf("default logger = %v, err = %v", c.logger, err)
		}

		c, err = New(WithLogger(logger), WithEngine(okEngine()))
		if err != nil || c.logger != logger {
			t.Fatalf("logger = %p, want %p, err = %v", c.logger, logger, err)
		}

		derived, err := c.With()
		if err != nil || derived.logger != logger {
			t.Fatalf("derived logger = %p, want %p, err = %v", derived.logger, logger, err)
		}

		reset, err := c.With(WithLogger(nil))
		if err != nil || reset.logger == nil || reset.logger == logger {
			t.Fatalf("nil logger = %p, err = %v", reset.logger, err)
		}
	})
}
