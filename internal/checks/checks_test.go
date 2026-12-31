package checks

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/errordlien/honeycomb/internal/settings"
)

func TestGatewayFix(t *testing.T) {
	synapse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"versions":["v1.1"]}`) }))
	defer synapse.Close()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) }))
	defer down.Close()
	s := *settings.Defaults()
	fix := func(url string) string { return gatewayFix(context.Background(), http.DefaultClient, s, url) }

	if got := fix(synapse.URL); !strings.Contains(got, "honeycomb-synapse:8008") || !strings.Contains(got, "Docker network") {
		t.Errorf("proxy at fault, by name: %s", got)
	}
	s.Proxy.Upstream, s.Synapse.HostPort = "192.168.1.10:8008", 8118
	if got := fix(synapse.URL); !strings.Contains(got, "192.168.1.10:8118") || strings.Contains(got, "Docker network") {
		t.Errorf("proxy at fault, by address: %s", got)
	}
	if got := fix(down.URL); !strings.Contains(got, "Dashboard") {
		t.Errorf("Synapse at fault: %s", got)
	}
	var v struct{}
	if err := getJSON(context.Background(), http.DefaultClient, down.URL, &v); !badGateway(err) {
		t.Errorf("502 = %v", err)
	}
}
