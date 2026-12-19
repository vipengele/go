// Package daemon adapts a vipengele daemon to telemetry.
//
// Settings holds the telemetry configuration a daemon's own configuration embeds. Setup builds
// telemetry from Settings and registers its shutdown with the daemon. Runner is a daemon runner
// that keeps the telemetry alive for the daemon's lifetime. The observer Setup installs wires the
// daemon's runner, reload and update events to spans, metrics and log records.
package daemon
