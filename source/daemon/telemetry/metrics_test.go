package telemetry

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/contrib/instrumentation/host"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

// refusingProvider is a MeterProvider whose Meters fail to register a callback in the scopes of
// refused, and record the scope of each callback they register in registered.
type refusingProvider struct {
	noop.MeterProvider
	refused    map[string]error
	registered []string
}

func (p *refusingProvider) Meter(scope string, _ ...metric.MeterOption) metric.Meter {
	return &refusingMeter{provider: p, scope: scope}
}

type refusingMeter struct {
	noop.Meter
	provider *refusingProvider
	scope    string
}

func (m *refusingMeter) RegisterCallback(metric.Callback, ...metric.Observable) (metric.Registration, error) {
	if err := m.provider.refused[m.scope]; err != nil {
		return nil, err
	}
	m.provider.registered = append(m.provider.registered, m.scope)
	return noop.Registration{}, nil
}

func TestStartProcessMetricsNamesEachFailureAndRegistersTheRest(t *testing.T) {
	runtimeErr, hostErr := errors.New("no runtime callback"), errors.New("no host callback")
	for _, tc := range []struct {
		name       string
		refused    map[string]error
		want       []string
		registered []string
	}{
		{
			name:       "runtime",
			refused:    map[string]error{runtime.ScopeName: runtimeErr},
			want:       []string{"telemetry: runtime metrics: no runtime callback"},
			registered: []string{host.ScopeName},
		},
		{
			name:       "host",
			refused:    map[string]error{host.ScopeName: hostErr},
			want:       []string{"telemetry: host metrics: no host callback"},
			registered: []string{runtime.ScopeName},
		},
		{
			name:    "both",
			refused: map[string]error{runtime.ScopeName: runtimeErr, host.ScopeName: hostErr},
			want: []string{
				"telemetry: runtime metrics: no runtime callback",
				"telemetry: host metrics: no host callback",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mp := &refusingProvider{refused: tc.refused}
			err := startProcessMetrics(mp)
			if err == nil {
				t.Fatal("startProcessMetrics = nil, want an error")
			}
			if got, want := err.Error(), strings.Join(tc.want, "\n"); got != want {
				t.Errorf("error = %q, want %q", got, want)
			}
			for _, refused := range tc.refused {
				if !errors.Is(err, refused) {
					t.Errorf("error %v does not wrap %v", err, refused)
				}
			}
			if !slices.Equal(mp.registered, tc.registered) {
				t.Errorf("registered = %v, want %v", mp.registered, tc.registered)
			}
		})
	}
}
