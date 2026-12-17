package telemetry

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func validEnabled() Config {
	c := DefaultConfig()
	c.Enabled = true
	c.ServiceName = "svc"

	return c
}

func TestDefaultConfigIsDisabledAndValid(t *testing.T) {
	t.Parallel()

	got := DefaultConfig()
	want := Config{
		Exporter:        ExporterOTLPGRPC,
		SampleRatio:     1,
		MetricsInterval: time.Minute,
		Traces:          true,
		Metrics:         true,
		Logs:            true,
	}
	if got != want {
		t.Errorf("DefaultConfig() = %+v, want %+v", got, want)
	}

	if err := got.Validate(); err != nil {
		t.Errorf("DefaultConfig().Validate() = %v, want nil", err)
	}
}

func TestConfigValidateAcceptsEveryExporterAndAnEmptyEndpoint(t *testing.T) {
	t.Parallel()

	for _, e := range []Exporter{ExporterOTLPGRPC, ExporterOTLPHTTP, ExporterStdout, ExporterNone} {
		c := validEnabled()
		c.Exporter = e
		c.Endpoint = ""
		if err := c.Validate(); err != nil {
			t.Errorf("Validate() with exporter %q and empty endpoint = %v, want nil", e, err)
		}
	}
}

func TestConfigValidateNamesTheKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*Config)
		key    string
	}{
		{"unknown exporter", func(c *Config) { c.Exporter = "jaeger" }, "exporter"},
		{"empty exporter", func(c *Config) { c.Exporter = "" }, "exporter"},
		{"negative sample ratio", func(c *Config) { c.SampleRatio = -0.1 }, "sample_ratio"},
		{"sample ratio above one", func(c *Config) { c.SampleRatio = 1.5 }, "sample_ratio"},
		{"NaN sample ratio", func(c *Config) { c.SampleRatio = math.NaN() }, "sample_ratio"},
		{"empty service name", func(c *Config) { c.ServiceName = "" }, "service_name"},
		{"zero metrics interval", func(c *Config) { c.MetricsInterval = 0 }, "metrics_interval"},
		{"negative metrics interval", func(c *Config) { c.MetricsInterval = -time.Second }, "metrics_interval"},
		{"metrics interval below the minimum", func(c *Config) { c.MetricsInterval = 999 * time.Millisecond }, "metrics_interval"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := validEnabled()
			tt.mutate(&c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.key) {
				t.Errorf("Validate() = %v, want an error naming %q", err, tt.key)
			}
		})
	}
}

func TestConfigValidateAcceptsTheMinimumMetricsInterval(t *testing.T) {
	t.Parallel()

	c := validEnabled()
	c.MetricsInterval = MinMetricsInterval
	if err := c.Validate(); err != nil {
		t.Errorf("metrics_interval %v: Validate() = %v, want nil", c.MetricsInterval, err)
	}
}

func TestConfigValidateAcceptsTheBoundsOfTheSampleRatio(t *testing.T) {
	t.Parallel()

	for _, r := range []float64{0, 1} {
		c := validEnabled()
		c.SampleRatio = r
		if err := c.Validate(); err != nil {
			t.Errorf("sample_ratio %v: Validate() = %v, want nil", r, err)
		}
	}
}

func TestConfigValidateChecksEnabledOnlyKeysOnlyWhenTheyApply(t *testing.T) {
	t.Parallel()

	disabled := DefaultConfig()
	disabled.MetricsInterval = 0
	if err := disabled.Validate(); err != nil {
		t.Errorf("disabled Config with no service_name and zero metrics_interval: Validate() = %v, want nil", err)
	}

	noMetrics := validEnabled()
	noMetrics.Metrics = false
	noMetrics.MetricsInterval = 0
	if err := noMetrics.Validate(); err != nil {
		t.Errorf("Config with metrics off and zero metrics_interval: Validate() = %v, want nil", err)
	}
}

func TestConfigKeys(t *testing.T) {
	t.Parallel()

	keys := map[string]string{
		"Enabled":         "enabled",
		"ServiceName":     "service_name",
		"Exporter":        "exporter",
		"Endpoint":        "endpoint",
		"Insecure":        "insecure",
		"SampleRatio":     "sample_ratio",
		"MetricsInterval": "metrics_interval",
		"Traces":          "traces",
		"Metrics":         "metrics",
		"Logs":            "logs",
	}
	typ := reflect.TypeFor[Config]()
	if typ.NumField() != len(keys) {
		t.Errorf("Config has %d fields, want %d", typ.NumField(), len(keys))
	}

	for field, key := range keys {
		f, ok := typ.FieldByName(field)
		if !ok {
			t.Errorf("Config has no field %s", field)

			continue
		}

		if got := f.Tag.Get("config"); got != key {
			t.Errorf("Config.%s config key = %q, want %q", field, got, key)
		}

		if f.Tag.Get("doc") == "" {
			t.Errorf("Config.%s has no doc tag", field)
		}
	}
}

// A credential in Config would be written to a configuration file and printed by any dump of the
// configuration; collector credentials go through WithHeaders.
func TestConfigHoldsNoCredential(t *testing.T) {
	t.Parallel()

	forbidden := []string{"header", "token", "password", "secret", "credential", "key", "auth"}
	typ := reflect.TypeFor[Config]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		for _, name := range []string{f.Name, f.Tag.Get("config"), f.Tag.Get("doc")} {
			lower := strings.ToLower(name)
			for _, word := range forbidden {
				if strings.Contains(lower, word) {
					t.Errorf("Config.%s: %q contains %q, which names a credential", f.Name, name, word)
				}
			}
		}
	}
}

func TestConfigValidateEndpoint(t *testing.T) {
	t.Parallel()

	const password = "s3cret-pass"

	valid := []string{"localhost:4317", "collector.example.org:4318", "[::1]:4317", "10.0.0.1:4317", ""}
	for _, e := range []Exporter{ExporterOTLPGRPC, ExporterOTLPHTTP} {
		for _, ep := range valid {
			c := validEnabled()
			c.Exporter = e
			c.Endpoint = ep
			if err := c.Validate(); err != nil {
				t.Errorf("Validate() with exporter %q and endpoint %q = %v, want nil", e, ep, err)
			}
		}

		invalid := map[string]string{
			"space":            "a b:1",
			"credential URL":   "https://user:" + password + "@host:4318",
			"scheme":           "http://host:4318",
			"missing port":     "host",
			"empty port":       "host:",
			"non-numeric port": "host:abc",
			"empty host":       ":4317",
			"path":             "host:4318/v1",
			"bad escape":       "%zz:4318",
			"IPv6 zone":        "[fe80::1%en0]:4318",
		}
		for name, ep := range invalid {
			c := validEnabled()
			c.Exporter = e
			c.Endpoint = ep
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), "endpoint") {
				t.Errorf("%s, exporter %q: Validate() = %v, want an error naming endpoint", name, e, err)

				continue
			}

			if got := err.Error(); got != "telemetry: endpoint is not host:port" || strings.Contains(got, password) {
				t.Errorf("%s, exporter %q: Validate() = %q, want the fixed message without the endpoint", name, e, got)
			}
		}
	}
}

func TestConfigValidateIgnoresTheEndpointUnlessItIsUsed(t *testing.T) {
	t.Parallel()

	for _, e := range []Exporter{ExporterStdout, ExporterNone} {
		c := validEnabled()
		c.Exporter = e
		c.Endpoint = "not a host:port"
		if err := c.Validate(); err != nil {
			t.Errorf("Validate() with exporter %q and a malformed endpoint = %v, want nil", e, err)
		}
	}

	c := validEnabled()
	c.Enabled = false
	c.Endpoint = "not a host:port"
	if err := c.Validate(); err != nil {
		t.Errorf("disabled Config with a malformed endpoint: Validate() = %v, want nil", err)
	}
}
