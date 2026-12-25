package httpserver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/securityctx"
	"go.vipengele.org/host"
)

func builderHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func mustBuild(t *testing.T, b *Builder) *http.Server {
	t.Helper()
	srv, err := b.Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return srv
}

// serveStatus serves a GET of path with the authorization header, when there is one, and the
// headers given as name, value pairs, and returns the status.
func serveStatus(srv *http.Server, path, authorization string, headers ...string) int {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Host = "127.0.0.1"
	if authorization != "" {
		r.Header.Set("Authorization", authorization)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, r)
	return rec.Code
}

func bufferLogger() (*logging.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return logging.Wrap(slog.NewTextHandler(&buf, nil), logging.HandlerOptions{}), &buf
}

func tokenAuth() Authenticator {
	return BearerToken(func() string { return "secret" }, securityctx.User("alice"))
}

func TestBuilderRejectsInvalidValues(t *testing.T) {
	for name, configure := range map[string]func(*Builder) *Builder{
		"nil logger":        func(b *Builder) *Builder { return b.Logger(nil) },
		"nil tls config":    func(b *Builder) *Builder { return b.TLS(nil) },
		"nil authenticator": func(b *Builder) *Builder { return b.Authenticator(nil) },
		"nil token func":    func(b *Builder) *Builder { return b.BearerTokenFunc(nil, securityctx.User("alice")) },
		"invalid token principal": func(b *Builder) *Builder {
			return b.BearerTokenFunc(func() string { return "secret" }, securityctx.User(""))
		},
		"nil token principal": func(b *Builder) *Builder {
			return b.BearerTokenFunc(func() string { return "secret" }, nil)
		},
		"negative read header":       func(b *Builder) *Builder { return b.Timeouts(Timeouts{ReadHeader: -time.Second}) },
		"negative read":              func(b *Builder) *Builder { return b.Timeouts(Timeouts{Read: -time.Second}) },
		"negative write":             func(b *Builder) *Builder { return b.Timeouts(Timeouts{Write: -time.Second}) },
		"negative idle":              func(b *Builder) *Builder { return b.Timeouts(Timeouts{Idle: -time.Second}) },
		"cache control with newline": func(b *Builder) *Builder { return b.CacheControl("no-store\r\nX: y") },
		"cache control with 0x1f":    func(b *Builder) *Builder { return b.CacheControl("no-store\x1f") },
		"cache control with 0x7f":    func(b *Builder) *Builder { return b.CacheControl("no-store\x7f") },
		"zero max body bytes":        func(b *Builder) *Builder { return b.MaxBodyBytes(0) },
		"negative max body len":      func(b *Builder) *Builder { return b.MaxBodyBytes(-1) },
	} {
		t.Run(name, func(t *testing.T) {
			srv, err := configure(New(builderHandler())).Build(context.Background())
			if err == nil {
				t.Fatal("Build succeeded, want an error")
			}
			if srv != nil {
				t.Errorf("srv = %v, want nil", srv)
			}
		})
	}
}

func TestBuilderNilAuthenticatorFactoryIsErrNilAuthenticator(t *testing.T) {
	_, err := New(builderHandler()).Authenticator(nil).Build(context.Background())
	if !errors.Is(err, ErrNilAuthenticator) {
		t.Errorf("err = %v, want ErrNilAuthenticator", err)
	}
}

func TestBuilderKeepsTheFirstErrorAndIgnoresLaterCalls(t *testing.T) {
	logger, logs := bufferLogger()
	b := New(builderHandler()).MaxBodyBytes(0)
	original := b.logger
	_, first := b.Build(context.Background())
	if first == nil {
		t.Fatal("Build succeeded, want an error")
	}

	b.Logger(nil).HostedBy(nil).Logger(logger).Addr("0.0.0.0:8080").MaxBodyBytes(64)
	b.TLS(&tls.Config{MinVersion: tls.VersionTLS12})

	_, err := b.Build(context.Background())
	if err == nil || err.Error() != first.Error() {
		t.Errorf("err = %v, want the first error %v", err, first)
	}
	if !strings.Contains(err.Error(), "max body bytes") {
		t.Errorf("err = %v, want the max body bytes error", err)
	}
	if out := logs.String(); out != "" {
		t.Errorf("log = %q, want nothing from a logger set after the error", out)
	}
	if b.addr != "" {
		t.Errorf("addr = %q, want it empty", b.addr)
	}
	if b.tls != nil {
		t.Errorf("tls = %v, want nil", b.tls)
	}
	if b.maxBodyBytes != DefaultMaxBodyBytes {
		t.Errorf("maxBodyBytes = %d, want %d", b.maxBodyBytes, DefaultMaxBodyBytes)
	}
	if b.logger != original {
		t.Error("logger changed after the error, want the logger held before the later calls")
	}
}

func TestBuilderIgnoresEverySetterAfterAnError(t *testing.T) {
	b := New(builderHandler()).MaxBodyBytes(0)
	defaults := New(builderHandler()).timeouts

	b.AllowedHosts("a.example").
		AllowedOrigins("https://a.example").
		Authenticator(Static(BearerToken(func() string { return "secret" }, securityctx.User("alice")))).
		BearerTokenFunc(func() string { return "secret" }, securityctx.User("alice")).
		UnauthenticatedPaths("/livez").
		Timeouts(Timeouts{Read: time.Second}).
		HostedBy(secondaryHost(t))

	if b.hostedBy != nil {
		t.Error("hostedBy set after the error, want nil")
	}
	if b.hosts != nil {
		t.Errorf("hosts = %v, want none", b.hosts)
	}
	if b.origins != nil {
		t.Errorf("origins = %v, want none", b.origins)
	}
	if b.authFactory != nil {
		t.Error("authFactory set after the error, want nil")
	}
	if b.openPaths != nil {
		t.Errorf("openPaths = %v, want none", b.openPaths)
	}
	if b.timeouts != defaults {
		t.Errorf("timeouts = %+v, want the defaults %+v", b.timeouts, defaults)
	}
}

func TestBuildRoutesOptionsStarThroughTheMiddleware(t *testing.T) {
	srv := mustBuild(t, New(builderHandler()).
		BearerTokenFunc(func() string { return "secret" }, securityctx.User("alice")))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	go func() { _ = srv.Serve(l) }()
	defer func() { _ = srv.Close() }()

	conn, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("OPTIONS * HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("ReadResponse: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("OPTIONS * without credentials: status = %d, want 401", resp.StatusCode)
	}
}

func TestBuilderReportsANilHandlerBeforeARecordedError(t *testing.T) {
	srv, err := New(nil).Logger(nil).Build(context.Background())
	if !errors.Is(err, ErrNilHandler) {
		t.Errorf("err = %v, want ErrNilHandler", err)
	}
	if srv != nil {
		t.Errorf("srv = %v, want nil", srv)
	}
}

func TestBuilderTimeoutsOverrideOnlyNonZeroFields(t *testing.T) {
	srv := mustBuild(t, New(builderHandler()).
		Timeouts(Timeouts{ReadHeader: time.Second}).
		Timeouts(Timeouts{Idle: time.Minute}))

	for _, c := range []struct {
		name      string
		got, want time.Duration
	}{
		{"ReadHeaderTimeout", srv.ReadHeaderTimeout, time.Second},
		{"ReadTimeout", srv.ReadTimeout, DefaultReadTimeout},
		{"WriteTimeout", srv.WriteTimeout, DefaultWriteTimeout},
		{"IdleTimeout", srv.IdleTimeout, time.Minute},
	} {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}

func TestBuilderNegativeTimeoutChangesNoField(t *testing.T) {
	b := New(builderHandler()).Timeouts(Timeouts{ReadHeader: time.Second, Idle: -time.Second})
	if b.timeouts.ReadHeader != DefaultReadHeaderTimeout {
		t.Errorf("ReadHeader = %v, want the default", b.timeouts.ReadHeader)
	}
}

func TestBuilderTLSClonesAndRaisesMinVersion(t *testing.T) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS10, ServerName: "example"} //nolint:gosec // the minimum Build raises
	b := New(builderHandler()).TLS(cfg)
	cfg.ServerName = "changed"
	srv := mustBuild(t, b)

	if srv.TLSConfig == nil || srv.TLSConfig == cfg {
		t.Fatalf("TLSConfig = %p, want a clone of %p", srv.TLSConfig, cfg)
	}
	if srv.TLSConfig.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %#x, want TLS 1.2", srv.TLSConfig.MinVersion)
	}
	if srv.TLSConfig.ServerName != "example" {
		t.Errorf("ServerName = %q, want the value when TLS was called", srv.TLSConfig.ServerName)
	}
	if cfg.MinVersion != tls.VersionTLS10 {
		t.Errorf("caller's MinVersion = %#x, want it unchanged", cfg.MinVersion)
	}

	high := mustBuild(t, New(builderHandler()).TLS(&tls.Config{MinVersion: tls.VersionTLS13}))
	if high.TLSConfig.MinVersion != tls.VersionTLS13 {
		t.Errorf("MinVersion = %#x, want TLS 1.3 kept", high.TLSConfig.MinVersion)
	}
}

func TestBuilderBuildsServersThatShareNoTLSConfig(t *testing.T) {
	b := New(builderHandler()).TLS(&tls.Config{ServerName: "example", MinVersion: tls.VersionTLS12})
	first := mustBuild(t, b)
	first.TLSConfig.ServerName = "mutated"
	first.TLSConfig.MinVersion = tls.VersionTLS13

	second := mustBuild(t, b)
	if second.TLSConfig == first.TLSConfig {
		t.Fatal("both servers share one TLSConfig")
	}
	if second.TLSConfig.ServerName != "example" || second.TLSConfig.MinVersion != tls.VersionTLS12 {
		t.Errorf("second TLSConfig = %q, %#x; want example, TLS 1.2",
			second.TLSConfig.ServerName, second.TLSConfig.MinVersion)
	}
}

func TestBuilderBuildsServersThatShareNoTLSSliceOrPool(t *testing.T) {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"h2", "http/1.1"},
		ClientCAs:  x509.NewCertPool(),
		RootCAs:    x509.NewCertPool(),
	}
	b := New(builderHandler()).TLS(cfg)
	first := mustBuild(t, b)
	second := mustBuild(t, b)

	first.TLSConfig.NextProtos[0] = "mutated"
	first.TLSConfig.ClientCAs.AddCert(&x509.Certificate{Raw: []byte("test ca"), RawSubject: []byte("test ca")})
	first.TLSConfig.RootCAs.AddCert(&x509.Certificate{Raw: []byte("test root"), RawSubject: []byte("test root")})
	third := mustBuild(t, b)

	empty := x509.NewCertPool()
	if first.TLSConfig.ClientCAs.Equal(empty) || first.TLSConfig.RootCAs.Equal(empty) {
		t.Fatal("the first server's pools are empty after AddCert")
	}
	for name, srv := range map[string]*http.Server{"second": second, "third": third} {
		if got := srv.TLSConfig.NextProtos; len(got) != 2 || got[0] != "h2" || got[1] != "http/1.1" {
			t.Errorf("%s NextProtos = %q, want [h2 http/1.1]", name, got)
		}
		if !srv.TLSConfig.ClientCAs.Equal(empty) {
			t.Errorf("%s ClientCAs holds the certificate added to the first server's pool", name)
		}
		if !srv.TLSConfig.RootCAs.Equal(empty) {
			t.Errorf("%s RootCAs holds the certificate added to the first server's pool", name)
		}
	}
	if cfg.NextProtos[0] != "h2" || !cfg.ClientCAs.Equal(empty) || !cfg.RootCAs.Equal(empty) {
		t.Error("the caller's config changed with the first server's")
	}
}

func TestBuilderRaisesTheMinVersionOfAConfigForClient(t *testing.T) {
	perClient := &tls.Config{MinVersion: tls.VersionTLS10, NextProtos: []string{"h2"}} //nolint:gosec // the minimum the wrapper raises
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			return perClient, nil
		},
	}
	srv := mustBuild(t, New(builderHandler()).TLS(cfg))

	got, err := srv.TLSConfig.GetConfigForClient(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatalf("GetConfigForClient: %v", err)
	}
	if got == perClient {
		t.Fatal("GetConfigForClient returned the callback's own config, want a clone")
	}
	if got.MinVersion < tls.VersionTLS12 {
		t.Errorf("MinVersion = %#x, want at least TLS 1.2", got.MinVersion)
	}
	if perClient.MinVersion != tls.VersionTLS10 {
		t.Errorf("callback's config MinVersion = %#x, want it unchanged", perClient.MinVersion)
	}
}

// selfSignedCertificate returns a certificate for name, signed by its own key.
func selfSignedCertificate(t *testing.T, name string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestCloneTLSRebindsNameToCertificateToItsOwnCertificates(t *testing.T) {
	elsewhere := selfSignedCertificate(t, "c.example")
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		Certificates: []tls.Certificate{
			selfSignedCertificate(t, "a.example"),
			selfSignedCertificate(t, "b.example"),
		},
	}
	cfg.BuildNameToCertificate()                        //nolint:staticcheck // the deprecated map cloneTLS rebinds
	cfg.NameToCertificate["c.example"] = &elsewhere     //nolint:staticcheck // an entry outside Certificates
	cfg.NameToCertificate["www.c.example"] = &elsewhere //nolint:staticcheck // a second name aliasing that entry
	original := cfg.NameToCertificate["a.example"]      //nolint:staticcheck // the deprecated map cloneTLS rebinds
	originalDER := original.Certificate[0]

	clone := cloneTLS(cfg)

	for name, i := range map[string]int{"a.example": 0, "b.example": 1} {
		if got := clone.NameToCertificate[name]; got != &clone.Certificates[i] { //nolint:staticcheck // the deprecated map cloneTLS rebinds
			t.Errorf("clone NameToCertificate[%q] does not point at clone.Certificates[%d]", name, i)
		}
	}
	external := clone.NameToCertificate["c.example"] //nolint:staticcheck // the deprecated map cloneTLS rebinds
	switch {
	case external == nil:
		t.Error("clone NameToCertificate[c.example] is nil")
	case external == &elsewhere:
		t.Error("clone NameToCertificate[c.example] shares the caller's certificate, want a copy")
	case !bytes.Equal(external.Certificate[0], elsewhere.Certificate[0]) || external.PrivateKey != elsewhere.PrivateKey:
		t.Error("clone NameToCertificate[c.example] does not hold the caller's certificate")
	}
	if alias := clone.NameToCertificate["www.c.example"]; alias != external { //nolint:staticcheck // the deprecated map cloneTLS rebinds
		t.Error("clone NameToCertificate[www.c.example] does not alias the same copy as c.example")
	}

	clone.Certificates[0] = selfSignedCertificate(t, "a.example")
	if got := cfg.NameToCertificate["a.example"]; got != original || !bytes.Equal(got.Certificate[0], originalDER) { //nolint:staticcheck // the deprecated map cloneTLS rebinds
		t.Error("replacing the clone's certificate changed the original's NameToCertificate entry")
	}
	if !bytes.Equal(cfg.Certificates[0].Certificate[0], originalDER) {
		t.Error("replacing the clone's certificate changed the original's Certificates")
	}
	if bytes.Equal(clone.NameToCertificate["a.example"].Certificate[0], originalDER) { //nolint:staticcheck // the deprecated map cloneTLS rebinds
		t.Error("the clone's NameToCertificate entry still serves the replaced certificate")
	}

	second := cloneTLS(cfg)
	secondExternal := second.NameToCertificate["c.example"] //nolint:staticcheck // the deprecated map cloneTLS rebinds
	if secondExternal == external {
		t.Error("two clones share the NameToCertificate copy of c.example")
	}
	*external = selfSignedCertificate(t, "c.example")
	if !bytes.Equal(secondExternal.Certificate[0], elsewhere.Certificate[0]) {
		t.Error("replacing the first clone's external entry changed the second clone's")
	}
	if got := cfg.NameToCertificate["c.example"]; got != &elsewhere || !bytes.Equal(got.Certificate[0], elsewhere.Certificate[0]) { //nolint:staticcheck // the deprecated map cloneTLS rebinds
		t.Error("replacing the first clone's external entry changed the original's")
	}
}

func TestCloneTLSKeepsANilNameToCertificateEntryNil(t *testing.T) {
	cfg := &tls.Config{
		MinVersion:        tls.VersionTLS12,
		NameToCertificate: map[string]*tls.Certificate{"nil.example": nil}, //nolint:staticcheck // the deprecated map cloneTLS rebinds
	}

	clone := cloneTLS(cfg)

	got, ok := clone.NameToCertificate["nil.example"] //nolint:staticcheck // the deprecated map cloneTLS rebinds
	if !ok || got != nil {
		t.Errorf("clone NameToCertificate[nil.example] = %v, present %t, want a present nil entry", got, ok)
	}
}

func TestBuilderKeepsTheResultOfAConfigForClientThatReturnsNoConfig(t *testing.T) {
	want := errors.New("no config")
	for name, result := range map[string]*tls.Config{
		"nil config":     nil,
		"non-nil config": {},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := &tls.Config{
				MinVersion: tls.VersionTLS12,
				GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
					return result, want
				},
			}
			srv := mustBuild(t, New(builderHandler()).TLS(cfg))

			got, err := srv.TLSConfig.GetConfigForClient(&tls.ClientHelloInfo{})
			if got != nil || err != want {
				t.Errorf("GetConfigForClient = %v, %v; want nil, %v", got, err, want)
			}
		})
	}
}

func TestBuilderReturnsNilFromAConfigForClientThatReturnsNothing(t *testing.T) {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			return nil, nil
		},
	}
	srv := mustBuild(t, New(builderHandler()).TLS(cfg))

	got, err := srv.TLSConfig.GetConfigForClient(&tls.ClientHelloInfo{})
	if got != nil || err != nil {
		t.Errorf("GetConfigForClient = %v, %v; want nil, nil", got, err)
	}
}

func TestBuilderCopiesTheListsItIsGiven(t *testing.T) {
	hosts := []string{"app.example"}
	origins := []string{"https://app.example"}
	paths := []string{"/livez"}
	b := New(builderHandler()).
		AllowedHosts(hosts...).
		AllowedOrigins(origins...).
		UnauthenticatedPaths(paths...).
		BearerTokenFunc(func() string { return "secret" }, securityctx.User("alice"))
	mustBuild(t, b)
	hosts[0], origins[0], paths[0] = "evil.example", "https://evil.example", "/jobs"

	srv := mustBuild(t, b)
	r := httptest.NewRequest(http.MethodGet, "/livez", nil)
	r.Host = "app.example"
	r.Header.Set("Origin", "https://app.example")
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Errorf("listed host, origin and open path: status = %d, want 200", rec.Code)
	}
	if got := serveStatus(srv, "/jobs", ""); got != http.StatusUnauthorized {
		t.Errorf("/jobs without a token: status = %d, want 401", got)
	}
}

func TestBuilderListsAddUp(t *testing.T) {
	srv := mustBuild(t, New(builderHandler()).
		AllowedOrigins("https://a.example").
		AllowedOrigins("https://b.example").
		BearerTokenFunc(func() string { return "secret" }, securityctx.User("alice")).
		UnauthenticatedPaths("/livez").
		UnauthenticatedPaths("/readyz"))

	for _, origin := range []string{"https://a.example", "https://b.example"} {
		if got := serveStatus(srv, "/livez", "", "Origin", origin); got != http.StatusOK {
			t.Errorf("origin %s: status = %d, want 200", origin, got)
		}
	}
	if got := serveStatus(srv, "/readyz", ""); got != http.StatusOK {
		t.Errorf("/readyz: status = %d, want 200", got)
	}
}

func TestBuilderWarnsOnEveryBuildOfAnExposedPlainServer(t *testing.T) {
	logger, logs := bufferLogger()
	b := New(builderHandler()).Logger(logger).Addr(":8080")
	mustBuild(t, b)
	mustBuild(t, b)

	if n := strings.Count(logs.String(), "exposed over plain HTTP beyond loopback"); n != 2 {
		t.Errorf("log %q has %d plain HTTP warnings, want 2", logs.String(), n)
	}

	logs.Reset()
	mustBuild(t, New(builderHandler()).Logger(logger).Addr(":8443").TLS(&tls.Config{MinVersion: tls.VersionTLS12}))
	mustBuild(t, New(builderHandler()).Logger(logger).Addr("127.0.0.1:8080"))
	if out := logs.String(); out != "" {
		t.Errorf("log = %q, want nothing with TLS or on loopback", out)
	}
}

func TestBuilderMaxBodyBytesSetsTheLimit(t *testing.T) {
	srv := mustBuild(t, New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v map[string]string
		if err := DecodeJSON(r, &v); err != nil {
			var re *RequestError
			if errors.As(err, &re) {
				w.WriteHeader(re.Status)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})).MaxBodyBytes(64))

	post := func(body string) int {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r.Host = "127.0.0.1"
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, r)
		return rec.Code
	}
	if got := post(`{"k":"` + strings.Repeat("a", 10) + `"}`); got != http.StatusNoContent {
		t.Errorf("body under the limit: status = %d, want 204", got)
	}
	if got := post(`{"k":"` + strings.Repeat("a", 100) + `"}`); got != http.StatusRequestEntityTooLarge {
		t.Errorf("body over the limit: status = %d, want 413", got)
	}
}

func TestBuilderCacheControl(t *testing.T) {
	for name, tc := range map[string]struct {
		configure func(*Builder) *Builder
		ok, want  string
	}{
		"default": {configure: func(b *Builder) *Builder { return b }, ok: "no-store", want: "no-store"},
		"custom":  {configure: func(b *Builder) *Builder { return b.CacheControl("max-age=60") }, ok: "max-age=60", want: "no-store"},
		"empty":   {configure: func(b *Builder) *Builder { return b.CacheControl("") }, ok: "", want: "no-store"},
		"spaced":  {configure: func(b *Builder) *Builder { return b.CacheControl("private, max-age=60") }, ok: "private, max-age=60", want: "no-store"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := mustBuild(t, tc.configure(New(builderHandler())))

			rec := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Host = "127.0.0.1"
			srv.Handler.ServeHTTP(rec, r)
			if got := rec.Header().Get("Cache-Control"); got != tc.ok {
				t.Errorf("served response: Cache-Control = %q, want %q", got, tc.ok)
			}

			rec = httptest.NewRecorder()
			r = httptest.NewRequest(http.MethodGet, "/", nil)
			r.Host = "evil.example"
			srv.Handler.ServeHTTP(rec, r)
			if rec.Code != http.StatusMisdirectedRequest {
				t.Fatalf("status = %d, want 421", rec.Code)
			}
			if got := rec.Header().Get("Cache-Control"); got != tc.want {
				t.Errorf("refusal: Cache-Control = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBuilderAuthenticatesAllButTheUnauthenticatedPaths(t *testing.T) {
	srv := mustBuild(t, New(builderHandler()).
		BearerTokenFunc(func() string { return "secret" }, securityctx.User("alice")).
		UnauthenticatedPaths("/livez"))

	if got := serveStatus(srv, "/livez", ""); got != http.StatusOK {
		t.Errorf("/livez without a token: status = %d, want 200", got)
	}
	if got := serveStatus(srv, "/jobs", ""); got != http.StatusUnauthorized {
		t.Errorf("/jobs without a token: status = %d, want 401", got)
	}
	if got := serveStatus(srv, "/jobs", "Bearer secret"); got != http.StatusOK {
		t.Errorf("/jobs with the token: status = %d, want 200", got)
	}
}

func TestBuilderStaticAuthenticatorIsUsed(t *testing.T) {
	srv := mustBuild(t, New(builderHandler()).Authenticator(Static(tokenAuth())))
	if got := serveStatus(srv, "/", ""); got != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", got)
	}
	if got := serveStatus(srv, "/", "Bearer secret"); got != http.StatusOK {
		t.Errorf("with the token: status = %d, want 200", got)
	}
}

func TestBuilderCallsTheFactoryOncePerBuild(t *testing.T) {
	var bindings []*Binding
	b := New(builderHandler()).Authenticator(func(bd *Binding) Authenticator {
		bindings = append(bindings, bd)
		if len(bindings) == 1 {
			bd.UnauthenticatedPaths("/first")
		}
		return tokenAuth()
	})

	first := mustBuild(t, b)
	second := mustBuild(t, b)

	if len(bindings) != 2 {
		t.Fatalf("factory called %d times, want 2", len(bindings))
	}
	if bindings[0] == bindings[1] {
		t.Error("both Builds share one Binding")
	}
	if got := serveStatus(first, "/first", ""); got != http.StatusOK {
		t.Errorf("first server /first: status = %d, want 200", got)
	}
	if got := serveStatus(second, "/first", ""); got != http.StatusUnauthorized {
		t.Errorf("second server /first: status = %d, want 401", got)
	}
}

func TestBindingUnauthenticatedPathsAddToTheBuilders(t *testing.T) {
	b := New(builderHandler()).
		UnauthenticatedPaths("/livez").
		Authenticator(func(bd *Binding) Authenticator {
			bd.UnauthenticatedPaths("/readyz")
			bd.UnauthenticatedPaths("/probe/")
			return tokenAuth()
		})
	srv := mustBuild(t, b)

	for _, path := range []string{"/livez", "/readyz", "/probe/x"} {
		if got := serveStatus(srv, path, ""); got != http.StatusOK {
			t.Errorf("%s without a token: status = %d, want 200", path, got)
		}
	}
	if got := serveStatus(srv, "/jobs", ""); got != http.StatusUnauthorized {
		t.Errorf("/jobs without a token: status = %d, want 401", got)
	}
	if len(b.openPaths) != 1 {
		t.Errorf("builder open paths = %q, want only its own", b.openPaths)
	}
}

func TestBindingNilErrorHandlerFailsTheBuild(t *testing.T) {
	_, err := New(builderHandler()).
		Authenticator(func(bd *Binding) Authenticator {
			bd.ErrorHandler(nil)
			bd.ErrorHandler(envelopeHandler{})
			return tokenAuth()
		}).Build(context.Background())
	if !errors.Is(err, errNilErrorHandler) {
		t.Errorf("err = %v, want errNilErrorHandler", err)
	}
}

func TestBuilderDoesNotCallTheFactoryWhenAnErrorIsRecorded(t *testing.T) {
	calls := 0
	_, err := New(builderHandler()).
		Authenticator(func(*Binding) Authenticator {
			calls++
			return tokenAuth()
		}).
		MaxBodyBytes(0).
		Build(context.Background())
	if err == nil {
		t.Fatal("Build succeeded, want an error")
	}
	if calls != 0 {
		t.Errorf("factory called %d times, want 0", calls)
	}

	_, err = New(nil).Authenticator(func(*Binding) Authenticator {
		calls++
		return tokenAuth()
	}).Build(context.Background())
	if !errors.Is(err, ErrNilHandler) {
		t.Errorf("err = %v, want ErrNilHandler", err)
	}
	if calls != 0 {
		t.Errorf("factory called %d times with a nil handler, want 0", calls)
	}
}

func TestBuilderUsesTheLastAuthenticator(t *testing.T) {
	calls := 0
	replaced := func(*Binding) Authenticator {
		calls++
		return tokenAuth()
	}

	srv := mustBuild(t, New(builderHandler()).
		Authenticator(replaced).
		BearerTokenFunc(func() string { return "other" }, securityctx.User("alice")))
	if calls != 0 {
		t.Errorf("replaced factory called %d times, want 0", calls)
	}
	if got := serveStatus(srv, "/", "Bearer other"); got != http.StatusOK {
		t.Errorf("token of the last BearerTokenFunc: status = %d, want 200", got)
	}
	if got := serveStatus(srv, "/", "Bearer secret"); got != http.StatusUnauthorized {
		t.Errorf("token of the superseded Authenticator: status = %d, want 401", got)
	}

	srv = mustBuild(t, New(builderHandler()).
		BearerTokenFunc(func() string { return "other" }, securityctx.User("alice")).
		Authenticator(replaced))
	if calls != 1 {
		t.Errorf("last factory called %d times, want 1", calls)
	}
	if got := serveStatus(srv, "/", "Bearer secret"); got != http.StatusOK {
		t.Errorf("token of the last Authenticator: status = %d, want 200", got)
	}
	if got := serveStatus(srv, "/", "Bearer other"); got != http.StatusUnauthorized {
		t.Errorf("token of the superseded BearerTokenFunc: status = %d, want 401", got)
	}
}

func TestBindingRetainedPastTheFactoryChangesNothing(t *testing.T) {
	var retained *Binding
	b := New(builderHandler()).Authenticator(func(bd *Binding) Authenticator {
		retained = bd
		return tokenAuth()
	})
	srv := mustBuild(t, b)

	retained.UnauthenticatedPaths("/x")
	retained.fail(errors.New("late"))

	if got := serveStatus(srv, "/x", ""); got != http.StatusUnauthorized {
		t.Errorf("/x on the built server: status = %d, want 401", got)
	}
	if got := serveStatus(mustBuild(t, b), "/x", ""); got != http.StatusUnauthorized {
		t.Errorf("/x on a later server: status = %d, want 401", got)
	}
	if len(retained.openPaths) != 0 {
		t.Errorf("retained binding open paths = %q, want none", retained.openPaths)
	}
	if retained.err != nil {
		t.Errorf("retained binding err = %v, want nil", retained.err)
	}
}

func TestBindingTakesRegistrationsFromGoroutinesTheFactoryWaitsFor(t *testing.T) {
	b := New(builderHandler()).Authenticator(func(bd *Binding) Authenticator {
		var wg sync.WaitGroup
		for _, path := range []string{"/a", "/b"} {
			wg.Go(func() { bd.UnauthenticatedPaths(path) })
		}
		wg.Wait()
		return tokenAuth()
	})
	srv := mustBuild(t, b)

	for _, path := range []string{"/a", "/b"} {
		if got := serveStatus(srv, path, ""); got != http.StatusOK {
			t.Errorf("%s without a token: status = %d, want 200", path, got)
		}
	}
}

func TestBindingRegistrationAfterTheFactoryReturnsIsDropped(t *testing.T) {
	var (
		retained *Binding
		late     sync.WaitGroup
		release  = make(chan struct{})
		calls    int
	)
	// The first factory call leaves a goroutine that registers once the second call releases it,
	// strictly after the first factory has returned and while the second Build runs.
	b := New(builderHandler()).Authenticator(func(bd *Binding) Authenticator {
		calls++
		if calls == 1 {
			retained = bd
			late.Go(func() {
				<-release
				bd.UnauthenticatedPaths("/late")
				bd.fail(errors.New("late"))
			})
		} else {
			close(release)
		}
		return tokenAuth()
	})

	first := mustBuild(t, b)
	second := mustBuild(t, b)
	late.Wait()

	for name, srv := range map[string]*http.Server{"first": first, "second": second} {
		if got := serveStatus(srv, "/late", ""); got != http.StatusUnauthorized {
			t.Errorf("%s server /late: status = %d, want 401", name, got)
		}
	}
	if len(retained.openPaths) != 0 {
		t.Errorf("retained binding open paths = %q, want none", retained.openPaths)
	}
	if retained.err != nil {
		t.Errorf("retained binding err = %v, want nil", retained.err)
	}
}

func TestBuilderFailsOnANilAuthenticatorResult(t *testing.T) {
	for name, factory := range map[string]func(*Binding) Authenticator{
		"factory returns nil": func(*Binding) Authenticator { return nil },
		"Static(nil)":         Static(nil),
		"factory returns typed nil": func(*Binding) Authenticator {
			var a *typedNilAuth
			return a
		},
		"Static(typed nil)": Static((*typedNilAuth)(nil)),
	} {
		t.Run(name, func(t *testing.T) {
			srv, err := New(builderHandler()).Authenticator(factory).Build(context.Background())
			if !errors.Is(err, ErrNilAuthenticator) {
				t.Errorf("err = %v, want ErrNilAuthenticator", err)
			}
			if srv != nil {
				t.Errorf("srv = %v, want nil", srv)
			}
		})
	}
}

// typedNilAuth is an Authenticator whose methods panic on a nil receiver.
type typedNilAuth struct{ challenge string }

func (a *typedNilAuth) Authenticate(*http.Request) (securityctx.Principal, error) {
	return securityctx.User("alice"), nil
}
func (a *typedNilAuth) Challenge() string { return a.challenge }

func TestBuilderFailsWhenTheFactoryRecordsAnErrorOnTheBuilder(t *testing.T) {
	b := New(builderHandler())
	b.Authenticator(func(*Binding) Authenticator {
		b.MaxBodyBytes(0)
		return tokenAuth()
	})
	srv, first := b.Build(context.Background())
	if first == nil {
		t.Fatal("Build succeeded, want the max body bytes error")
	}
	if srv != nil {
		t.Errorf("srv = %v, want nil", srv)
	}
	if !strings.Contains(first.Error(), "max body bytes") {
		t.Errorf("err = %v, want the max body bytes error", first)
	}
	if _, second := b.Build(context.Background()); second == nil || second.Error() != first.Error() {
		t.Errorf("second Build err = %v, want %v", second, first)
	}
}

func TestBuilderReportsTheBuilderErrorOfAFactoryThatReturnsNil(t *testing.T) {
	b := New(builderHandler())
	b.Authenticator(func(*Binding) Authenticator {
		b.MaxBodyBytes(0)
		return nil
	})
	for _, attempt := range []string{"first", "second"} {
		srv, err := b.Build(context.Background())
		if err == nil || !strings.Contains(err.Error(), "max body bytes") {
			t.Errorf("%s Build err = %v, want the max body bytes error", attempt, err)
		}
		if errors.Is(err, ErrNilAuthenticator) {
			t.Errorf("%s Build err = %v, want the Builder error, not ErrNilAuthenticator", attempt, err)
		}
		if srv != nil {
			t.Errorf("%s Build srv = %v, want nil", attempt, srv)
		}
	}
}

func TestBuilderFailsOnABindingError(t *testing.T) {
	bad := errors.New("bad binding value")
	b := New(builderHandler()).Authenticator(func(bd *Binding) Authenticator {
		bd.fail(bad)
		bd.fail(errors.New("second"))
		return tokenAuth()
	})
	srv, err := b.Build(context.Background())
	if !errors.Is(err, bad) {
		t.Errorf("err = %v, want the first Binding error", err)
	}
	if srv != nil {
		t.Errorf("srv = %v, want nil", srv)
	}
}

func TestBuilderPropagatesAFactoryPanic(t *testing.T) {
	var retained *Binding
	b := New(builderHandler()).Authenticator(func(bd *Binding) Authenticator {
		retained = bd
		panic("factory")
	})

	func() {
		defer func() {
			if v := recover(); v != "factory" {
				t.Errorf("recovered %v, want the factory's panic", v)
			}
		}()
		_, _ = b.Build(context.Background())
		t.Error("Build returned, want it to panic")
	}()

	retained.UnauthenticatedPaths("/x")
	if len(retained.openPaths) != 0 {
		t.Errorf("binding open paths = %q after the factory panicked, want none", retained.openPaths)
	}
}

func TestBuilderDefaults(t *testing.T) {
	srv := mustBuild(t, New(builderHandler()).Addr("127.0.0.1:0"))

	if srv.Addr != "127.0.0.1:0" {
		t.Errorf("Addr = %q, want 127.0.0.1:0", srv.Addr)
	}
	if srv.ReadHeaderTimeout != DefaultReadHeaderTimeout || srv.ReadTimeout != DefaultReadTimeout ||
		srv.WriteTimeout != DefaultWriteTimeout || srv.IdleTimeout != DefaultIdleTimeout {
		t.Errorf("timeouts = %v, %v, %v, %v; want the defaults",
			srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout)
	}
	if srv.MaxHeaderBytes != DefaultMaxHeaderBytes {
		t.Errorf("MaxHeaderBytes = %d, want %d", srv.MaxHeaderBytes, DefaultMaxHeaderBytes)
	}
	if srv.TLSConfig != nil {
		t.Errorf("TLSConfig = %v, want nil", srv.TLSConfig)
	}
	if srv.BaseContext != nil {
		t.Error("BaseContext is set, want nil")
	}
	if srv.ErrorLog == nil {
		t.Error("ErrorLog is nil, want the logger's")
	}
	if got := serveStatus(srv, "/jobs", ""); got != http.StatusOK {
		t.Errorf("without an authenticator: status = %d, want 200", got)
	}
}

func TestBuildInstallsRequestID(t *testing.T) {
	serve := func(srv *http.Server, inbound string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = "127.0.0.1"
		if inbound != "" {
			r.Header.Set("X-Request-Id", inbound)
		}
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, r)
		return rec
	}
	logger, _ := bufferLogger()
	srv := mustBuild(t, New(builderHandler()).Logger(logger))

	if id := serve(srv, "").Header().Get("X-Request-Id"); len(id) != 32 {
		t.Fatalf("generated id = %q, want 32 hex digits", id)
	}
	if id := serve(srv, "abc-123").Header().Get("X-Request-Id"); id != "abc-123" {
		t.Fatalf("kept id = %q, want abc-123", id)
	}

	panicking := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })
	srv = mustBuild(t, New(panicking).Logger(logger))
	rec := serve(srv, "abc-123")
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("X-Request-Id") != "abc-123" {
		t.Fatalf("panic response = %d, id %q; want 500 carrying abc-123", rec.Code, rec.Header().Get("X-Request-Id"))
	}
}

func TestBuildKeepsTheCORSHeadersOnAPanicsResponse(t *testing.T) {
	panicking := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Partial", "1")
		panic("boom")
	})
	serve := func(srv *http.Server, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = "127.0.0.1"
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		r.Header.Set("X-Request-Id", "abc-123")
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, r)
		return rec
	}
	logger, _ := bufferLogger()

	rec := serve(mustBuild(t, New(panicking).Logger(logger).
		AllowedOrigins("https://app.example.com").
		CORS(CORSOptions{Methods: []string{"GET"}, Credentials: true, ExposeHeaders: []string{"X-Request-Id"}})),
		"https://app.example.com")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("with CORS: status = %d, want 500", rec.Code)
	}
	for name, want := range map[string]string{
		"Access-Control-Allow-Origin":      "https://app.example.com",
		"Access-Control-Allow-Credentials": "true",
		"Access-Control-Expose-Headers":    "X-Request-Id",
		"X-Request-Id":                     "abc-123",
	} {
		if got := rec.Header().Get(name); got != want {
			t.Errorf("with CORS: %s = %q, want %q", name, got, want)
		}
	}
	if vary := rec.Header().Values("Vary"); !slices.Contains(vary, "Origin") {
		t.Errorf("with CORS: Vary = %q, want it to contain Origin", vary)
	}
	if got := rec.Header().Get("X-Partial"); got != "" {
		t.Errorf("with CORS: X-Partial = %q, want the handler's headers dropped", got)
	}

	rec = serve(mustBuild(t, New(panicking).Logger(logger)), "")
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("X-Request-Id") != "abc-123" {
		t.Fatalf("without CORS: response = %d, id %q; want 500 carrying abc-123", rec.Code, rec.Header().Get("X-Request-Id"))
	}
	for name := range rec.Header() {
		if strings.HasPrefix(name, "Access-Control-") || name == "X-Partial" {
			t.Errorf("without CORS: header %s = %q, want it absent", name, rec.Header().Values(name))
		}
	}
}

func TestBuilderIgnoresCacheControlAndCORSAfterAnError(t *testing.T) {
	b := New(builderHandler()).MaxBodyBytes(0)
	_, first := b.Build(context.Background())
	if first == nil {
		t.Fatal("Build succeeded, want an error")
	}

	b.CacheControl("max-age=60").CORS(CORSOptions{Methods: []string{"GET"}})

	if b.cacheControl != "no-store" {
		t.Errorf("cacheControl = %q, want it unchanged", b.cacheControl)
	}
	if b.cors != nil {
		t.Errorf("cors = %+v, want nil", b.cors)
	}
	if _, err := b.Build(context.Background()); err == nil || err.Error() != first.Error() {
		t.Errorf("err = %v, want the first error %v", err, first)
	}
}

func secondaryHost(t *testing.T, opts ...host.Option) *host.Host {
	t.Helper()
	h, err := host.New(append([]host.Option{host.Secondary()}, opts...)...)
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	return h
}

func TestHostedBuilderLogsToTheExplicitLoggerElseTheHosts(t *testing.T) {
	for name, tc := range map[string]struct {
		configure             func(b *Builder, h *host.Host, explicit *logging.Logger) *Builder
		wantHost, wantWritten bool
	}{
		"host logger":      {func(b *Builder, h *host.Host, _ *logging.Logger) *Builder { return b.HostedBy(h) }, true, false},
		"logger then host": {func(b *Builder, h *host.Host, l *logging.Logger) *Builder { return b.Logger(l).HostedBy(h) }, false, true},
		"host then logger": {func(b *Builder, h *host.Host, l *logging.Logger) *Builder { return b.HostedBy(h).Logger(l) }, false, true},
		"discarding logger": {func(b *Builder, h *host.Host, _ *logging.Logger) *Builder {
			return b.Logger(logging.Discard()).HostedBy(h)
		}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			hostLogger, hostOut := bufferLogger()
			explicit, explicitOut := bufferLogger()
			h := secondaryHost(t, host.WithLogger(hostLogger))
			srv := mustBuild(t, tc.configure(New(builderHandler()), h, explicit))
			serveStatus(srv, "/orders", "")

			if got := strings.Contains(hostOut.String(), "/orders"); got != tc.wantHost {
				t.Errorf("host logger written = %t, want %t: %q", got, tc.wantHost, hostOut)
			}
			if got := strings.Contains(explicitOut.String(), "/orders"); got != tc.wantWritten {
				t.Errorf("explicit logger written = %t, want %t: %q", got, tc.wantWritten, explicitOut)
			}
			if members := h.Members(); len(members) != 1 || members[0].Name() != "http" {
				t.Errorf("Members = %v, want the server", members)
			}
		})
	}
}

func TestUnhostedBuilderLogsNowhere(t *testing.T) {
	var out bytes.Buffer
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))

	serveStatus(mustBuild(t, New(builderHandler()).Addr(":0")), "/orders", "")

	if out.Len() != 0 {
		t.Errorf("logged %q, want nothing", &out)
	}
}

func TestHostedByNilHostIsAnError(t *testing.T) {
	if _, err := New(builderHandler()).HostedBy(nil).Build(context.Background()); err == nil {
		t.Error("Build = nil error, want one")
	}
}

func TestHostedBuilderThatFailsAddsNoMember(t *testing.T) {
	h := secondaryHost(t)
	for name, b := range map[string]*Builder{
		"nil handler":    New(nil).HostedBy(h),
		"recorded error": New(builderHandler()).HostedBy(h).Logger(nil),
		"cors":           New(builderHandler()).HostedBy(h).CORS(CORSOptions{}),
		"factory": New(builderHandler()).HostedBy(h).
			Authenticator(func(*Binding) Authenticator { return nil }),
	} {
		if _, err := b.Build(context.Background()); err == nil {
			t.Errorf("%s: Build = nil error, want one", name)
		}
	}
	if members := h.Members(); len(members) != 0 {
		t.Errorf("Members = %v, want none", members)
	}
}

func TestHostedBuilderServeIsAnErrorThatAddsNothing(t *testing.T) {
	h := secondaryHost(t)
	// An address that cannot be bound tells a bind attempt from the refusal.
	err := New(builderHandler()).HostedBy(h).Addr("invalid address").Serve(context.Background(), time.Second)
	var op *net.OpError
	if err == nil || errors.As(err, &op) {
		t.Errorf("Serve = %v, want the hosted builder refused", err)
	}
	if err := New(nil).HostedBy(h).Serve(context.Background(), time.Second); !errors.Is(err, ErrNilHandler) {
		t.Errorf("Serve with a nil handler = %v, want ErrNilHandler", err)
	}
	if members := h.Members(); len(members) != 0 {
		t.Errorf("Members = %v, want none", members)
	}
}
