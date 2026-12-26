package telemetry

import (
	"context"
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/propagation"
	"go.vipengele.org/commons/redaction"
	"go.vipengele.org/httpclient"
	telemetry "go.vipengele.org/telemetry/core"
)

// FilterName is the name of the Filter that Filter returns, under which a chain holds it.
const FilterName = "telemetry"

// Option configures Filter.
type Option func(*options)

// options is what the Options given to Filter set.
type options struct {
	// redact rewrites the client span's error text; nil drops it.
	redact  func(string) string
	baggage bool
}

// WithBaggage makes the Filter propagate with t's propagator, so each request carries the context's
// W3C baggage beside its traceparent. Baggage holds whatever the service and the requests it serves
// put there: internal identifiers, and values an inbound caller chose, which the core's propagator
// extracts from the inbound request. Every host the client calls receives them, so a client takes
// WithBaggage only when every host it calls is inside the trust boundary.
func WithBaggage() Option {
	return func(o *options) {
		o.baggage = true
	}
}

// WithRedaction gives the client span red, the Redaction the service builds its logger with, so
// spans and log records are redacted by one rule: the Error status description otelhttp sets from
// the error of a failed request or of a failed read of the response body, and the exception.message
// of an error a Filter inside the chain records on the span, are then redacted by red. Without it the
// span keeps the error's type and drops its text. Only that status description and the exception
// events are rewritten: other events and span attributes carry their text as written. red redacts
// text as the logger does, so a credential it does not match reaches the collector, and a service
// adds a Redaction.Pattern rule for it. The zero Redaction redacts nothing, so passing it exports
// every error text as written.
//
// The error text is the text of the error the Transport the Filter wraps returns, the URL it names
// included.
//
// It reaches the client span alone. A span a caller starts itself is redacted only when the service
// builds telemetry/core with telemetry.WithSpanErrorText and the same Redaction:
//
//	red := redaction.NewRedaction().HTTP()
//	tel, err := telemetry.New(ctx, cfg, telemetry.WithSpanErrorText(redaction.New(red).Text))
//	...
//	f, ok := telemetry.Filter(tel, telemetry.WithRedaction(red))
func WithRedaction(red redaction.Redaction) Option {
	return func(o *options) {
		o.redact = redaction.New(red).Text
	}
}

// Filter returns the httpclient Filter that sends each request through otelhttp, using t's tracer
// and meter providers, so each request is a client span and a set of HTTP client metrics, and the
// request carries the span's W3C traceparent. The request carries no baggage: baggage can hold
// internal identifiers and values an inbound caller chose, and the Filter sends every request to
// whatever host it names. WithBaggage propagates it, for a client whose hosts are all inside the
// trust boundary. The Filter is named FilterName and placed at httpclient.OrderObservability,
// outside the retry Filter, so a request sent more than once is one span and every attempt carries
// the same traceparent.
//
// A disabled or nil t returns a nil Filter and false. httpclient refuses a nil Filter, so a caller
// adds the Filter only when Filter reports true, and the chain of a client whose telemetry is off is
// left unchanged:
//
//	opts := []httpclient.Option{httpclient.WithBaseURL(base)}
//	if f, ok := telemetry.Filter(tel); ok {
//		opts = append(opts, httpclient.WithFilter(f))
//	}
//
// The span is named by the method. Its url.full is the request's URL, query included, as otelhttp
// records it. Headers are not recorded.
//
// The span carries error text as WithRedaction describes; a Filter inside the chain finds that span
// in the request's context and its error text is redacted the same way.
func Filter(t *telemetry.Telemetry, opts ...Option) (httpclient.Filter, bool) {
	if !t.Enabled() {
		return nil, false
	}

	var o options
	for _, opt := range opts {
		opt(&o)
	}

	tracerProvider := telemetry.RedactingTracerProvider(t.TracerProvider(), o.redact)
	meterProvider := t.MeterProvider()
	var propagator propagation.TextMapPropagator = propagation.TraceContext{}
	if o.baggage {
		propagator = t.Propagator()
	}

	return httpclient.NewFilter(FilterName, httpclient.OrderObservability, func(next httpclient.Transport) httpclient.Transport {
		instrumented := otelhttp.NewTransport(
			httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
				// req is otelhttp's own clone, whose Trailer is a copy: the body sets the trailer
				// values at EOF on the caller's map, so sending the copy would send empty trailers.
				req.Trailer, _ = req.Context().Value(trailerKey{}).(http.Header)

				return next.RoundTrip(req)
			}),
			otelhttp.WithTracerProvider(tracerProvider),
			otelhttp.WithMeterProvider(meterProvider),
			otelhttp.WithPropagators(propagator),
		)

		return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			return instrumented.RoundTrip(req.WithContext(context.WithValue(req.Context(), trailerKey{}, req.Trailer)))
		})
	}), true
}

// trailerKey is the context key under which the Filter hands the caller's Trailer map to the
// Transport otelhttp wraps.
type trailerKey struct{}
