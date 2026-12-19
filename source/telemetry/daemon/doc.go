// Package daemon adapts a vipengele daemon to telemetry.
//
// Settings is the telemetry section a daemon's own configuration holds, the keys of the core
// telemetry.Config. Setup builds the Telemetry from Settings and returns the Runners and Supervisor
// Options a tool appends to its daemon, both empty when telemetry is disabled. With this package
// imported as telemetrydaemon beside go.vipengele.org/daemon:
//
//	tel, err := telemetrydaemon.Setup(ctx, cfg.Telemetry, logger,
//		telemetrydaemon.WithErrorHandler(onTelemetryError))
//	if err != nil {
//		return err
//	}
//	sup, err := daemon.New(append(tel.Runners(), runners...), append(tel.Options(), opts...)...)
//	if err != nil {
//		return err
//	}
//	runErr := sup.Run(ctx)
//
//	// Run can end before it starts a Runner (the instance lock is held, the update guard rolls the
//	// update back, Boot fails), which leaves no stop phase for the Runner to flush in.
//	flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
//	defer cancel()
//	_ = tel.Telemetry().Shutdown(flushCtx)
//
// When telemetry is enabled, Setup makes the Telemetry the OpenTelemetry global and sends the records
// of the tool's Redacting logger to the exporter. The Runner it returns starts first and stops last:
// it starts the runtime and host process metrics, and its Stop flushes every signal and shuts the
// Telemetry down, the spans of the other Runners' shutdown included, within what remains of the
// Supervisor's grace period. Shutdown is idempotent, so the tool's own call after Run returns is
// safe and is what exports the signals of a Run that ended before any Runner started. The
// observer installed by the Options turns the Supervisor's runner, reload and update events into
// spans. A collector that is down never fails the daemon: its errors go to the WithErrorHandler sink.
package daemon
