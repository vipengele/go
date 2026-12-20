package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.vipengele.org/commons/redaction"
	telemetry "go.vipengele.org/telemetry/core"
)

// Attribute keys and the event name of a recorded error.
const (
	eventException    = "exception"
	attrExcType       = "exception.type"
	attrExcMessage    = "exception.message"
	attrExcStacktrace = "exception.stacktrace"
)

// Option configures Wrap.
type Option func(*options)

// options is what the Options given to Wrap set.
type options struct {
	redactor *redaction.Redactor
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
		o.redactor = redaction.New(red)
	}
}

// WithPublicEndpointFn makes the request fn reports true for a public endpoint: its span is a new
// root linked to the incoming span context instead of a continuation of it, so the caller's sampled
// flag and trace ID decide neither the sampling nor the trace ID. Baggage stays in the request
// context, so a service that propagates outbound carries it on. fn sees the request as otelhttp does,
// whose URL has no query, userinfo or fragment.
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
// Neither a URL's query nor its userinfo reaches the span: otelhttp records the URL attributes from
// a copy of the URL that keeps the scheme, host and path alone, and the handler still sees the
// request's own URL. Headers are not recorded, the request ID among them.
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
	instrumented := otelhttp.NewHandler(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveOriginal(w, r, next, o.redactor) }),
		"",
		handlerOpts...,
	)

	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveStripped(w, r, instrumented)
	})
}

// originalURLKey is the context key under which serveStripped keeps the request's URL for
// serveOriginal.
type originalURLKey struct{}

// serveStripped serves r through instrumented with a copy of r whose URL has no userinfo, query or
// fragment, since otelhttp records the request's span attributes from it and redacts only the values
// of a few query parameters it knows. A multipart form parsed on the copy is handed back to r, where net/http removes its files.
func serveStripped(w http.ResponseWriter, r *http.Request, instrumented http.Handler) {
	u := *r.URL
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""

	stripped := r.WithContext(context.WithValue(r.Context(), originalURLKey{}, r.URL))
	stripped.URL = &u

	defer func() {
		if stripped.MultipartForm != nil {
			r.MultipartForm = stripped.MultipartForm
		}
	}()

	instrumented.ServeHTTP(w, stripped)
}

// serveOriginal serves r, the request otelhttp hands on, through next with the URL serveStripped
// kept and the span of r's context made to redact error text with redactor. The
// Pattern next sets and a multipart form it parses are handed back to r, which otelhttp reads after
// next returns.
func serveOriginal(w http.ResponseWriter, r *http.Request, next http.Handler, redactor *redaction.Redactor) {
	if u, ok := r.Context().Value(originalURLKey{}).(*url.URL); ok {
		r.URL = u
	}

	span := trace.SpanFromContext(r.Context())
	inner := r.WithContext(trace.ContextWithSpan(r.Context(), redactingSpan{Span: span, redactor: redactor}))

	defer func() {
		r.Pattern = inner.Pattern
		if inner.MultipartForm != nil {
			r.MultipartForm = inner.MultipartForm
		}
	}()

	next.ServeHTTP(w, inner)
}

// redactingSpan is the server span as a handler finds it in its request's context. The Error status
// description and the exception.message of a recorded error or of an exception event are redacted by
// redactor, and dropped when it is nil; a recorded error keeps its type as exception.type.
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

// text returns s redacted by the span's redactor, or "" when it has none.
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
