package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.vipengele.org/commons/redaction"
	"go.vipengele.org/httpclient"
	telemetry "go.vipengele.org/telemetry/core"
)

// FilterName is the name of the Filter that Filter returns, under which a chain holds it.
const FilterName = "telemetry"

// Attribute keys and the event name of a recorded error.
const (
	eventException    = "exception"
	attrExcType       = "exception.type"
	attrExcMessage    = "exception.message"
	attrExcStacktrace = "exception.stacktrace"
)

// Option configures Filter.
type Option func(*options)

// options is what the Options given to Filter set.
type options struct {
	redactor *redaction.Redactor
	baggage  bool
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
// The error text is the text of the error the Transport the Filter wraps returns. httpclient's Engine
// cuts the URL of a *url.Error to its scheme, host and path; an Engine of another kind whose errors
// quote a URL's userinfo or query hands that text to red.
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
		o.redactor = redaction.New(red)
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
// The span is named by the method. Neither a URL's query nor its userinfo reaches the span: otelhttp
// records the URL attributes from a copy of the URL that keeps the scheme, host and path alone, and
// the Transport the Filter wraps still sends the request's own URL. Headers are not recorded.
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

	tracerProvider := redactingTracerProvider{TracerProvider: t.TracerProvider(), redactor: o.redactor}
	meterProvider := t.MeterProvider()
	var propagator propagation.TextMapPropagator = propagation.TraceContext{}
	if o.baggage {
		propagator = t.Propagator()
	}

	return httpclient.NewFilter(FilterName, httpclient.OrderObservability, func(next httpclient.Transport) httpclient.Transport {
		instrumented := otelhttp.NewTransport(
			httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
				return sendOriginal(req, next)
			}),
			otelhttp.WithTracerProvider(tracerProvider),
			otelhttp.WithMeterProvider(meterProvider),
			otelhttp.WithPropagators(propagator),
		)

		return httpclient.TransportFunc(func(req *http.Request) (*http.Response, error) {
			return sendStripped(req, instrumented)
		})
	}), true
}

// originalRequestKey is the context key under which sendStripped keeps the caller's request for
// sendOriginal.
type originalRequestKey struct{}

// sendStripped sends a copy of req through instrumented whose URL has no userinfo, query or
// fragment, since otelhttp records the span's URL attributes from it and redacts only the values of
// a few query parameters it knows. The opaque text of an opaque URL, which can hold both, is dropped
// too. req itself is left unchanged.
func sendStripped(req *http.Request, instrumented http.RoundTripper) (*http.Response, error) {
	u := *req.URL
	u.Opaque = ""
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""

	stripped := req.WithContext(context.WithValue(req.Context(), originalRequestKey{}, req))
	stripped.URL = &u

	return instrumented.RoundTrip(stripped)
}

// sendOriginal sends req, the request otelhttp hands on with the traceparent in its headers, through
// next with the URL and the Trailer map of the request sendStripped kept. otelhttp clones the
// request, and the clone's Trailer is a copy: the body sets the trailer values at EOF on the
// caller's map, so sending the copy would send empty trailers.
func sendOriginal(req *http.Request, next httpclient.Transport) (*http.Response, error) {
	if orig, ok := req.Context().Value(originalRequestKey{}).(*http.Request); ok {
		req = req.WithContext(req.Context())
		req.URL = orig.URL
		req.Trailer = orig.Trailer
	}

	return next.RoundTrip(req)
}

// redactingTracerProvider hands otelhttp tracers whose spans redact error text with redactor.
type redactingTracerProvider struct {
	trace.TracerProvider
	redactor *redaction.Redactor
}

// Tracer returns the named tracer of the provider, its spans redacting error text.
func (p redactingTracerProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return redactingTracer{Tracer: p.TracerProvider.Tracer(name, opts...), redactor: p.redactor}
}

// redactingTracer starts spans that redact error text with redactor.
type redactingTracer struct {
	trace.Tracer
	redactor *redaction.Redactor
}

// Start starts a span and returns it as a redactingSpan, in the returned context too, so a Filter
// inside the chain finds the redacting span.
func (t redactingTracer) Start(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	ctx, span := t.Tracer.Start(ctx, name, opts...)
	redacting := redactingSpan{Span: span, redactor: t.redactor}

	return trace.ContextWithSpan(ctx, redacting), redacting
}

// redactingSpan is the client span. The Error status description and the exception.message of a
// recorded error or of an exception event are redacted by redactor, and dropped when it is nil; a
// recorded error keeps its type as exception.type.
type redactingSpan struct {
	trace.Span
	redactor *redaction.Redactor
}

// SetStatus sets the status, with an Error description redacted.
func (s redactingSpan) SetStatus(code codes.Code, description string) {
	if code == codes.Error {
		description = s.text(description)
	}
	s.Span.SetStatus(code, description)
}

// RecordError records err as an exception event carrying errType(err) and its redacted text.
func (s redactingSpan) RecordError(err error, opts ...trace.EventOption) {
	if err == nil {
		return
	}
	attrs := []attribute.KeyValue{attribute.String(attrExcType, errType(err))}
	if s.redactor != nil {
		attrs = append(attrs, attribute.String(attrExcMessage, s.redactor.Text(err.Error())))
	}
	s.Span.AddEvent(eventException, s.eventOptions(opts, attrs)...)
}

// AddEvent adds the event, with the exception.message of an exception event redacted.
func (s redactingSpan) AddEvent(name string, opts ...trace.EventOption) {
	if name != eventException {
		s.Span.AddEvent(name, opts...)
		return
	}
	s.Span.AddEvent(name, s.eventOptions(opts, nil)...)
}

// eventOptions returns opts as one timestamp and the attributes of opts followed by extra, with
// every exception.message redacted and the exception.stacktrace AddEvent never writes dropped.
func (s redactingSpan) eventOptions(opts []trace.EventOption, extra []attribute.KeyValue) []trace.EventOption {
	cfg := trace.NewEventConfig(opts...)
	attrs := make([]attribute.KeyValue, 0, len(cfg.Attributes())+len(extra))
	for _, kv := range append(cfg.Attributes(), extra...) {
		switch kv.Key {
		case attrExcStacktrace:
		case attrExcMessage:
			if s.redactor != nil {
				attrs = append(attrs, attribute.String(attrExcMessage, s.redactor.Text(kv.Value.String())))
			}
		default:
			attrs = append(attrs, kv)
		}
	}
	return []trace.EventOption{trace.WithTimestamp(cfg.Timestamp()), trace.WithAttributes(attrs...)}
}

// text returns str redacted by the span's redactor, or "" when it has none.
func (s redactingSpan) text(str string) string {
	if s.redactor == nil {
		return ""
	}
	return s.redactor.Text(str)
}

// errType names err without its text: context.DeadlineExceeded or context.Canceled when err wraps
// one, else the type of the first error in the chain that is not a generic wrapper (errors.New,
// fmt.Errorf and errors.Join results), following a joined or multiply wrapped error through its
// first error only. A chain of generic errors only is named by the type of err itself.
func errType(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "context.DeadlineExceeded"
	}
	if errors.Is(err, context.Canceled) {
		return "context.Canceled"
	}
	for e := err; e != nil; {
		switch name := fmt.Sprintf("%T", e); name {
		case "*errors.errorString", "*fmt.wrapError", "*fmt.wrapErrors", "*errors.joinError":
		default:
			return name
		}
		switch u := e.(type) {
		case interface{ Unwrap() error }:
			e = u.Unwrap()
		case interface{ Unwrap() []error }:
			e = nil
			if errs := u.Unwrap(); len(errs) > 0 {
				e = errs[0]
			}
		default:
			e = nil
		}
	}
	return fmt.Sprintf("%T", err)
}
