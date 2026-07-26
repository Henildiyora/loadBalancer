package stats

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Henildiyora/loadBalancer/internal/backend"
	"github.com/Henildiyora/loadBalancer/internal/proxy"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func TestStatsEndpointShape(t *testing.T) {
	httpTargets := []*backend.BackendServer{
		backend.NewBackendServer(8081, backend.KindHTTP),
		backend.NewBackendServer(8082, backend.KindHTTP),
	}
	tcpTargets := []*backend.BackendServer{
		backend.NewBackendServer(9001, backend.KindTCP),
	}

	hp := proxy.NewHTTPProxy(httpTargets, proxy.RoundRobin)
	tp := proxy.NewTCPProxy(tcpTargets, proxy.RoundRobin)
	s := New(hp, tp)

	req := httptest.NewRequest(http.MethodGet, "/stats", nil)
	rr := httptest.NewRecorder()
	s.handleStats(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}

	var snap Snapshot
	if err := json.Unmarshal(rr.Body.Bytes(), &snap); err != nil {
		t.Fatalf("json: %v body=%s", err, rr.Body.String())
	}
	if snap.Algorithm != "round_robin" {
		t.Fatalf("expected algorithm round_robin, got %q", snap.Algorithm)
	}
	if len(snap.L7.Backends) != 2 {
		t.Fatalf("expected 2 L7 backends, got %d", len(snap.L7.Backends))
	}
	if len(snap.L4.Backends) != 1 {
		t.Fatalf("expected 1 L4 backend, got %d", len(snap.L4.Backends))
	}
}

func TestDashboardOK(t *testing.T) {
	s := New(proxy.NewHTTPProxy(nil, proxy.LeastConn), proxy.NewTCPProxy(nil, proxy.LeastConn))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	s.handleDashboard(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
}

func TestMetricsHandlerExposesLBSeries(t *testing.T) {
	// Trigger a counter so the series exists in the default registry.
	// (Unused GaugeVecs may not appear until Set — counters appear after Inc.)
	b := backend.NewBackendServer(19999, backend.KindHTTP)
	b.SetHealthy(false)
	hp := proxy.NewHTTPProxy([]*backend.BackendServer{b}, proxy.LeastConn)
	hp.Proxy.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://x/", nil))

	rr := httptest.NewRecorder()
	promhttp.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rr.Body.String()
	if !strings.Contains(body, "lb_no_backend_total") {
		t.Fatalf("expected lb_no_backend_total in metrics, got snippet:\n%s", truncate(body, 500))
	}
	if !strings.Contains(body, `algorithm="least_conn"`) {
		t.Fatalf("expected algorithm label in metrics")
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
