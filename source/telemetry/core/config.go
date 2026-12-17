package telemetry

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Exporter names where all three signals are sent.
type Exporter string

const (
	// ExporterOTLPGRPC sends every signal to an OTLP collector over gRPC.
	ExporterOTLPGRPC Exporter = "otlp_grpc"

	// ExporterOTLPHTTP sends every signal to an OTLP collector over HTTP with protobuf bodies.
	ExporterOTLPHTTP Exporter = "otlp_http"

	// ExporterStdout writes every signal as JSON to a writer, os.Stdout unless WithWriter sets one.
	ExporterStdout Exporter = "stdout"

	// ExporterNone builds no exporter: the providers record and drop.
	ExporterNone Exporter = "none"
)

// DefaultMetricsInterval is the time between two metric exports in DefaultConfig.
const DefaultMetricsInterval = time.Minute

// Config is the configuration section of a service's telemetry. It holds no credential: headers a
// collector requires are passed with WithHeaders, so they are never written to a configuration file.
type Config struct {
	// Enabled switches telemetry on. A disabled Config builds no SDK.
	Enabled bool `config:"enabled" doc:"Send traces, metrics and logs to the exporter."`

	// ServiceName is the service.name resource attribute every signal carries. It is required when
	// Enabled is set.
	ServiceName string `config:"service_name" doc:"Name of the service, the service.name resource attribute."`

	// Exporter names where the signals are sent: otlp_grpc, otlp_http, stdout or none.
	Exporter Exporter `config:"exporter" doc:"Where signals are sent: otlp_grpc, otlp_http, stdout or none."`

	// Endpoint is the host and port of the OTLP collector, without a scheme, path or credential. Empty
	// leaves it to the OTEL_EXPORTER_OTLP_* variables, then the SDK's default. It is not used by the
	// stdout and none exporters.
	Endpoint string `config:"endpoint" doc:"host:port of the OTLP collector; empty uses OTEL_EXPORTER_OTLP_* or the SDK default."`

	// Insecure sends OTLP without TLS. Headers given with WithHeaders then travel unencrypted, so set
	// it only for a collector on a trusted network.
	Insecure bool `config:"insecure" doc:"Connect to the OTLP collector without TLS."`

	// SampleRatio is the fraction of root traces sampled, from 0 to 1.
	SampleRatio float64 `config:"sample_ratio" doc:"Fraction of root traces sampled, from 0 to 1."`

	// MetricsInterval is the time between two metric exports. It must be positive when Enabled and
	// Metrics are set.
	MetricsInterval time.Duration `config:"metrics_interval" doc:"Time between two metric exports."`

	// Traces switches the trace signal on.
	Traces bool `config:"traces" doc:"Export traces."`

	// Metrics switches the metric signal on.
	Metrics bool `config:"metrics" doc:"Export metrics."`

	// Logs switches the log signal on.
	Logs bool `config:"logs" doc:"Export logs."`
}

// DefaultConfig returns the Config a service uses when its configuration sets no key: disabled, and
// once enabled, every signal over otlp_grpc, every trace sampled and metrics exported every minute.
func DefaultConfig() Config {
	return Config{
		Exporter:        ExporterOTLPGRPC,
		SampleRatio:     1,
		MetricsInterval: DefaultMetricsInterval,
		Traces:          true,
		Metrics:         true,
		Logs:            true,
	}
}

// Validate reports an unknown exporter and a sample_ratio outside 0..1 whether or not the Config is
// enabled, and, when it is, an empty service_name and a metrics_interval that is not positive while
// metrics are on. When it is enabled with an otlp_grpc or otlp_http exporter, a non-empty endpoint
// must be host:port: an endpoint that is not is reported without quoting it, since a pasted URL can
// carry a credential. Each error names the configuration key. An empty endpoint is valid.
func (c Config) Validate() error {
	var errs []error

	switch c.Exporter {
	case ExporterOTLPGRPC, ExporterOTLPHTTP, ExporterStdout, ExporterNone:
	default:
		errs = append(errs, fmt.Errorf(
			"telemetry: exporter %q is not one of otlp_grpc, otlp_http, stdout or none", c.Exporter))
	}

	// The negated range also rejects NaN.
	if !(c.SampleRatio >= 0 && c.SampleRatio <= 1) {
		errs = append(errs, fmt.Errorf("telemetry: sample_ratio %v is outside 0..1", c.SampleRatio))
	}

	if c.Enabled {
		if c.ServiceName == "" {
			errs = append(errs, errors.New("telemetry: service_name is required when enabled"))
		}

		if c.Metrics && c.MetricsInterval <= 0 {
			errs = append(errs, fmt.Errorf("telemetry: metrics_interval %v is not positive", c.MetricsInterval))
		}

		if (c.Exporter == ExporterOTLPGRPC || c.Exporter == ExporterOTLPHTTP) &&
			c.Endpoint != "" && !isHostPort(c.Endpoint) {
			errs = append(errs, errors.New("telemetry: endpoint is not host:port"))
		}
	}

	return errors.Join(errs...)
}

// isHostPort reports whether s is a host and a numeric port. It rejects the characters of a URL, a
// credential or a query, and whitespace.
func isHostPort(s string) bool {
	if strings.ContainsAny(s, "/@?#") || strings.ContainsFunc(s, unicode.IsSpace) {
		return false
	}

	host, port, err := net.SplitHostPort(s)
	if err != nil || host == "" {
		return false
	}

	_, err = strconv.ParseUint(port, 10, 16)

	return err == nil
}
