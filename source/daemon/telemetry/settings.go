package telemetry

import telemetry "go.vipengele.org/telemetry/core"

// Settings is the telemetry section of a daemon's configuration: the keys of the core
// telemetry.Config, enabled, service_name, exporter and the rest, with their `config` and `doc`
// tags. A tool holds it as a named field of its configuration struct tagged config:"telemetry",
// which gives the keys telemetry.enabled, telemetry.exporter and so on; the config project
// rejects an embedded field, so Settings is a type over telemetry.Config rather than a struct
// embedding it. Enabled switches telemetry on.
type Settings telemetry.Config

// DefaultSettings returns the Settings of telemetry.DefaultConfig: disabled, and once enabled,
// every signal over otlp_grpc.
func DefaultSettings() Settings {
	return Settings(telemetry.DefaultConfig())
}

// Config returns s as the core telemetry.Config.
func (s Settings) Config() telemetry.Config {
	return telemetry.Config(s)
}

// Validate reports what telemetry.Config.Validate reports for s.
func (s Settings) Validate() error {
	return s.Config().Validate()
}
