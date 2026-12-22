package telemetry

import (
	"errors"
	"fmt"

	"go.opentelemetry.io/contrib/instrumentation/host"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel/metric"
)

// startProcessMetrics registers the Go runtime metrics of the contrib runtime instrumentation and
// the host and process metrics of the contrib host instrumentation on mp. Each is read at every
// collection of mp and stops with mp's shutdown. It returns the registration errors of both, joined;
// one that fails leaves the other registered.
func startProcessMetrics(mp metric.MeterProvider) error {
	var errs []error
	if err := runtime.Start(runtime.WithMeterProvider(mp)); err != nil {
		errs = append(errs, fmt.Errorf("telemetry: runtime metrics: %w", err))
	}
	if err := host.Start(host.WithMeterProvider(mp)); err != nil {
		errs = append(errs, fmt.Errorf("telemetry: host metrics: %w", err))
	}
	return errors.Join(errs...)
}
