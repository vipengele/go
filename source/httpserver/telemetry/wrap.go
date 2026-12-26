package telemetry

import (
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/trace"
	"go.vipengele.org/commons/redaction"
	telemetry "go.vipengele.org/telemetry/core"
)

// Option configures Wrap.
type Option func(*options)

// options is what the Options given to Wrap set.
type options struct {
	// redact rewrites the server span's error text; nil drops it.
	redact func(string) string
	// publicEndpoint reports whether a request arrives from an untrusted caller; nil trusts every one.
	publicEndpoint func(*http.Request) bool
}

// WithRedaction gives the server span red, the Redaction the service builds its logger with, so
// spans and log records are redacted by one rule: the Error status description a handler sets on the
// request's span, and the exception.message of an error it records there, are then redacted by red.
// Without it the span keeps the error's type and drops its text. Only that status description and
// the exception events are rewritten: other events and span attributes a handler sets carry their text
// as written. red redacts text as the logger does,
// so a credential it does not match reaches the collector, and a service adds a Redaction.Pattern
// rule for it. The zero Redaction redacts nothing, so passing it exports every error text as written.
//
// It reaches the server span alone. The error text of a span a handler starts itself, through
// telemetry.Span or any tracer, is redacted only when the service builds telemetry/core with
// telemetry.WithSpanErrorText and the same Redaction; without that option those spans export their
// text as written:
//
//	red := redaction.NewRedaction().HTTP()
//	tel, err := telemetry.New(ctx, cfg, telemetry.WithSpanErrorText(redaction.New(red).Text))
//	...
//	telemetry.Wrap(tel, srv, telemetry.WithRedaction(red))
func WithRedaction(red redaction.Redaction) Option {
	return func(o *options) {
		o.redact = redaction.New(red).Text
	}
}

// WithPublicEndpointFn makes the request fn reports true for a public endpoint: its span is a new
// root linked to the incoming span context instead of a continuation of it, so the caller's sampled
// flag and trace ID decide neither the sampling nor the trace ID. Baggage stays in the request
// context, so a service that propagates outbound carries it on. fn sees the request as it
// arrived.
func WithPublicEndpointFn(fn func(*http.Request) bool) Option {
	return func(o *options) {
		o.publicEndpoint = fn
	}
}

// WithPublicEndpoint makes every request a public endpoint, as WithPublicEndpointFn describes.
func WithPublicEndpoint() Option {
	return WithPublicEndpointFn(func(*http.Request) bool { return true })
}

// Wrap sets srv's Handler to the handler it holds wrapped with otelhttp, using t's tracer and meter
// providers and propagator, so each request is a server span and a set of HTTP server metrics. By
// default the incoming traceparent and baggage are trusted: the span continues the incoming trace,
// and a client's sampled flag decides sampling under the core's ParentBased sampler, so any client
// can force a request to be sampled or unsampled. For a request WithPublicEndpoint or
// WithPublicEndpointFn selects, the incoming trace context is a link on a new root span, which the
// core's sampler decides and which has its own trace ID; the request's baggage stays in its context
// even then, so a service that propagates outbound carries it on. The wrap sits outside every
// middleware httpserver.Build installs, so Recover and the request log run inside the span, and a
// panic Recover answers with a 500 ends the span with the Error status. A disabled or nil t leaves
// srv's Handler unchanged.
//
// The span is named by the method, and by the method and route when a ServeMux sets Request.Pattern
// on the request the wrapper hands on. httpserver.Build hands its middlewares a copy of the request,
// so a ServeMux behind it sets the pattern on that copy and the span carries the method alone.
// otelhttp records the http.route attribute only from a pattern the request carries when the span
// starts, which a request reaching the outermost handler never does.
//
// The span's url.path and url.query are those of the request's URL, as otelhttp records them.
//
// Three request headers reach the span as the client wrote them, neither validated nor redacted by
// WithRedaction: Host as server.address and server.port, before AllowHosts checks it, User-Agent as
// user_agent.original, and the first entry of X-Forwarded-For as client.address. A client chooses
// its client.address unless a trusted proxy sets X-Forwarded-For. No other header is recorded, the
// request ID among them.
//
// The server span a handler finds in its request's context redacts the error text it is given, as
// WithRedaction describes. The spans the handler starts under it are redacted only by the core's
// WithSpanErrorText.
func Wrap(t *telemetry.Telemetry, srv *http.Server, opts ...Option) {
	if !t.Enabled() {
		return
	}

	var o options
	for _, opt := range opts {
		opt(&o)
	}

	next := srv.Handler
	// net/http serves a nil Handler with http.DefaultServeMux.
	if next == nil {
		next = http.DefaultServeMux
	}
	handlerOpts := []otelhttp.Option{
		otelhttp.WithTracerProvider(t.TracerProvider()),
		otelhttp.WithMeterProvider(t.MeterProvider()),
		otelhttp.WithPropagators(t.Propagator()),
	}
	if o.publicEndpoint != nil {
		handlerOpts = append(handlerOpts, otelhttp.WithPublicEndpointFn(o.publicEndpoint))
	}
	srv.Handler = otelhttp.NewHandler(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveRedacting(w, r, next, o.redact) }),
		"",
		handlerOpts...,
	)
}

// serveRedacting serves r, the request otelhttp hands on, through next with the span of r's context
// made to redact error text with redact, as telemetry.RedactingSpan describes. The Pattern next sets
// and a multipart form it parses are handed back to r, which otelhttp reads after next returns.
func serveRedacting(w http.ResponseWriter, r *http.Request, next http.Handler, redact func(string) string) {
	span := trace.SpanFromContext(r.Context())
	inner := r.WithContext(trace.ContextWithSpan(r.Context(), telemetry.RedactingSpan(span, redact)))

	defer func() {
		r.Pattern = inner.Pattern
		if inner.MultipartForm != nil {
			r.MultipartForm = inner.MultipartForm
		}
	}()

	next.ServeHTTP(w, inner)
}
