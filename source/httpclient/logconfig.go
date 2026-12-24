package httpclient

import "go.vipengele.org/commons/logging"

const defaultMaxLogBodyBytes int64 = 64 << 10

// LogConfig names what a Client's log record of a call carries beyond its summary. The zero value
// carries no header and no body. What is redacted in either is decided by the rules of the
// Client's logger; a logger with no rules writes them as given.
//
// Each is an attribute of the record's http group. The headers are request.headers, those of the last
// request handed to the Engine, and response.headers. The bodies are request.body, as the last
// request sent it, and response.body, as the caller read it. request.body_size or
// response.body_size, the number of bytes read, takes the place of a body over MaxBodyBytes, one not
// read to its end when the record is written, and one the logger's rules cannot redact. An empty
// body has neither, and nor has the connection of a 101 Switching Protocols response, which is never
// read.
//
// With ResponseBody the record is written when the response body is closed, and a response whose
// body is never closed gets no record. Request.JSON stops at the end of the value it decodes, which
// for a response without a Content-Length may leave the end of the body unread.
type LogConfig struct {
	RequestHeaders  bool `config:"request_headers" doc:"Log the headers of each request."`
	RequestBody     bool `config:"request_body" doc:"Log the body of each request."`
	ResponseHeaders bool `config:"response_headers" doc:"Log the headers of each response."`
	ResponseBody    bool `config:"response_body" doc:"Log the body of each response."`
	// MaxBodyBytes caps the size of a logged body: 0 selects 64 KiB and a negative value removes
	// the cap.
	MaxBodyBytes int64 `config:"max_body_bytes" doc:"Largest body that is logged, in bytes; zero means 64 KiB, negative no cap."`
}

// A LogBuilder builds the LogConfig of WithLogging. It starts from the zero LogConfig, and each
// method returns the LogBuilder.
type LogBuilder struct {
	cfg LogConfig
}

// RequestHeaders logs the headers of each request.
func (b *LogBuilder) RequestHeaders() *LogBuilder {
	b.cfg.RequestHeaders = true

	return b
}

// RequestBody logs the body of each request.
func (b *LogBuilder) RequestBody() *LogBuilder {
	b.cfg.RequestBody = true

	return b
}

// ResponseHeaders logs the headers of each response.
func (b *LogBuilder) ResponseHeaders() *LogBuilder {
	b.cfg.ResponseHeaders = true

	return b
}

// ResponseBody logs the body of each response.
func (b *LogBuilder) ResponseBody() *LogBuilder {
	b.cfg.ResponseBody = true

	return b
}

// MaxBodyBytes sets LogConfig.MaxBodyBytes.
func (b *LogBuilder) MaxBodyBytes(n int64) *LogBuilder {
	b.cfg.MaxBodyBytes = n

	return b
}

// WithLogger sets the Redacting logger a Client logs through, logging.Default() without it or for
// a nil l. Each record holds the request's path, and its error can quote it, so a credential in a
// path is logged unless l's rules find it in text; logging.Discard() writes no records.
func WithLogger(l *logging.Logger) Option {
	return func(c *config) {
		c.logger = l
	}
}

// WithLogConfig sets what a Client's log records carry, replacing what an earlier WithLogConfig or
// WithLogging set.
func WithLogConfig(cfg LogConfig) Option {
	return func(c *config) {
		c.logConfig = cfg
	}
}

// WithLogging is WithLogConfig with the LogConfig that configure builds.
func WithLogging(configure func(*LogBuilder)) Option {
	return func(c *config) {
		b := &LogBuilder{}
		configure(b)
		c.logConfig = b.cfg
	}
}
