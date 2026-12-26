package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	cfg "go.vipengele.org/config"

	"go.vipengele.org/cli/core/command/config"
	"go.vipengele.org/cli/spec"
	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/host"
)

// hostedConfiguration is the configuration [UseConfiguration] has a Host load for an App.
type hostedConfiguration struct {
	host *host.Host
	// register sets the configuration step of host when the command line needs one.
	register func()
	// hook takes the place of the hook of [WithConfig] in a command host runs.
	hook PreRunHook
	// value returns the text of the key of the loaded configuration, and "" without one.
	value func(key string) string
}

// UseConfiguration has h load the configuration of app, once for the process, as the configuration
// step of h ([host.ConfigureConfiguration]). It gives app what [WithConfig] of defaults gives it,
// the "config" group included, with the layers that option describes, [WithConfigOverlay] and
// [WithPathsLayout] included, and the environment of [host.Host.LookupEnv]. The commands h runs
// read what h loaded, through [ConfigFrom], and so does [host.Config]. [App.Execute] and
// [App.ExecuteArgs] load it as WithConfig does.
//
// The command line of h decides whether there is a configuration step, so that what runs without a
// configuration runs while the file is broken: a command annotated [spec.SkipConfig], --help, a
// completion request and a usage error have none. So every command is added to app before
// UseConfiguration is called; a command that needs a configuration h has not loaded fails with an
// error that says so. A configuration that does not load is a failure of [host.Host.Run], which
// [App.Report] writes.
//
// Call it before h runs, and leave the configuration step of h to it.
func UseConfiguration[T any](h *host.Host, app *App, defaults T) {
	WithConfig(defaults)(&app.settings)
	sources := func(h *host.Host) []cfg.Provider {
		dirs, err := paths.Resolve(app.identity, app.settings.pathsOptions(h.LookupEnv), paths.Config)
		if err != nil {
			return []cfg.Provider{failedLayer{fmt.Errorf("config: %w", err)}}
		}
		opts := config.Options[T]{LookupEnv: h.LookupEnv}
		if overlay := app.settings.configOverlay; overlay != nil {
			opts.Overlay, opts.OverlayAllow = overlay.resolve, overlay.allow
		}
		// With a LookupEnv of its own, the overlay resolves without an invocation.
		overlay, err := opts.OverlayPath(nil)
		if err != nil {
			return []cfg.Provider{failedLayer{err}}
		}
		layers := []cfg.Provider{cfg.File(filepath.Join(dirs.Config(), configFile))}
		if overlay != "" {
			layers = append(layers, cfg.File(overlay).Allow(opts.OverlayAllow...))
		}
		return append(layers, cfg.Env(app.identity.EnvPrefix, h.LookupEnv))
	}
	app.hostedConfig = &hostedConfiguration{
		host: h,
		register: func() {
			if parsed, ok := app.dryRun(h); ok {
				if _, skip := parsed.cmd.Annotation(spec.SkipConfig); !skip {
					host.ConfigureConfiguration(h, defaults, sources)
				}
			}
		},
		hook: func(ctx context.Context, _ *spec.Invocation, cmd spec.CommandInfo) (context.Context, error) {
			if _, skip := cmd.Annotation(spec.SkipConfig); skip {
				return ctx, nil
			}
			res, ok := host.Config[T](h)
			if !ok {
				return ctx, errors.New("config: the Host has loaded no configuration: " +
					"add every command to the App before UseConfiguration, and set no other configuration step")
			}
			return config.With(ctx, res), nil
		},
		value: func(key string) string {
			if res, ok := host.Config[T](h); ok {
				for _, source := range res.Sources() {
					if source.Key == key {
						return source.Value
					}
				}
			}
			return ""
		},
	}
	app.hostedConfig.register()
}

// failedLayer is a layer of configuration that cannot be read, which fails the load with err.
type failedLayer struct{ err error }

func (l failedLayer) Load(*cfg.Schema) ([]cfg.Entry, error) { return nil, l.err }

func (l failedLayer) Strict() bool { return false }
