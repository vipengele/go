package oauth

import (
	"testing"
	"time"
)

func TestTheDefaultTransportBoundsTheConnectionSetup(t *testing.T) {
	tr := defaultTransport()

	if tr.DialContext == nil || tr.TLSHandshakeTimeout != 10*time.Second || !tr.ForceAttemptHTTP2 || tr.Proxy == nil {
		t.Errorf("DialContext set: %t, TLSHandshakeTimeout: %s, ForceAttemptHTTP2: %t, Proxy set: %t",
			tr.DialContext != nil, tr.TLSHandshakeTimeout, tr.ForceAttemptHTTP2, tr.Proxy != nil)
	}

	if got := defaultDialer().Timeout; got != 30*time.Second {
		t.Errorf("the dialer has Timeout %s, want 30s", got)
	}
}
