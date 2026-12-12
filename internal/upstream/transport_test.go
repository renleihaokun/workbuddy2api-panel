package upstream

import (
	"testing"
	"time"
)

func TestSetResponseHeaderTimeoutThroughGuardTransport(t *testing.T) {
	c := New()
	c.SetResponseHeaderTimeout(42 * time.Second)
	tr := unwrapHTTPTransport(c.ChatHTTP.Transport)
	if tr == nil {
		t.Fatal("guard transport did not expose underlying http.Transport")
	}
	if tr.ResponseHeaderTimeout != 42*time.Second || c.HeaderTimeout != 42*time.Second {
		t.Fatalf("timeout not applied: transport=%s field=%s", tr.ResponseHeaderTimeout, c.HeaderTimeout)
	}
}
