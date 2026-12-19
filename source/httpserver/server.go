package httpserver

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"go.vipengele.org/commons/logging"
)

// The defaults of the server Build builds.
const (
	DefaultReadHeaderTimeout = 5 * time.Second
	DefaultReadTimeout       = 30 * time.Second
	DefaultWriteTimeout      = 30 * time.Second
	DefaultIdleTimeout       = 120 * time.Second
	DefaultMaxHeaderBytes    = 64 << 10
	DefaultMaxBodyBytes      = 1 << 20
)

// ErrNilHandler is what Build returns for a nil handler.
var ErrNilHandler = errors.New("httpserver: nil handler")

// errNilErrorHandler is what Builder.ErrorHandler and Binding.ErrorHandler record for a nil
// handler.
var errNilErrorHandler = errors.New("httpserver: nil error handler")

// CheckListener logs a Warn, with ctx, to logger when srv serves plain HTTP on l and the address l is bound
// to is reachable beyond loopback: its host is empty, unspecified (0.0.0.0, ::), an IP address
// that is not loopback, or a name other than "localhost". It is silent when srv has a TLSConfig,
// and for a listener whose network is not TCP, such as a Unix socket. Call it once l is bound, as
// the bound address is the one Build could only infer from srv.Addr. A nil logger logs to
// logging.Default(); a nil srv counts as plain HTTP, and a nil l is not checked.
func CheckListener(ctx context.Context, srv *http.Server, l net.Listener, logger *logging.Logger) {
	if l == nil || (srv != nil && srv.TLSConfig != nil) {
		return
	}
	if logger == nil {
		logger = logging.Default()
	}
	addr := l.Addr()
	if addr == nil || !strings.HasPrefix(addr.Network(), "tcp") {
		return
	}
	if exposedBeyondLoopback(addr.String()) {
		warnPlainHTTP(ctx, logger, addr.String())
	}
}

func warnPlainHTTP(ctx context.Context, logger *logging.Logger, addr string) {
	logger.WarnContext(ctx, "http server is exposed over plain HTTP beyond loopback", slog.String("addr", addr))
}

// exposedBeyondLoopback reports whether a server listening on addr, a "host:port" or a bare host,
// may be reached from beyond the loopback interface. Only "localhost", matched case-insensitively,
// and a loopback IP address are not.
func exposedBeyondLoopback(addr string) bool {
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	if host == "" {
		return true
	}
	if strings.EqualFold(host, "localhost") {
		return false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return true
	}
	return !ip.Unmap().IsLoopback()
}
