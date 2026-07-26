package stats

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Henildiyora/loadBalancer/internal/backend"
	"github.com/Henildiyora/loadBalancer/internal/proxy"
)

func TestStatsEndpointShape(t *testing.T) {
	httpTargets := []*backend.BackendServer{
		backend.NewBackendServer(8081, backend.KindHTTP),
		backend.NewBackendServer(8082, backend.KindHTTP),
	}
	tcpTargets := []*backend.BackendServer{
		backend.NewBackendServer(9001, backend.KindTCP),
	}

	hp := proxy.NewHTTPProxy(httpTargets)
	tp := proxy.NewTCPProxy(tcpTargets)
	s := New(hp, tp)

	req := httptest.NewRequest(http.MethodGet, "/stats", nil)
	rr := httptest.NewRecorder()
	s.handleStats(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("unexpected content-type %q", ct)
	}

	var snap Snapshot
	if err := json.Unmarshal(rr.Body.Bytes(), &snap); err != nil {
		t.Fatalf("json: %v body=%s", err, rr.Body.String())
	}
	if snap.GeneratedAt == "" {
		t.Fatal("missing generatedAt")
	}
	if len(snap.L7.Backends) != 2 {
		t.Fatalf("expected 2 L7 backends, got %d", len(snap.L7.Backends))
	}
	if len(snap.L4.Backends) != 1 {
		t.Fatalf("expected 1 L4 backend, got %d", len(snap.L4.Backends))
	}
	if snap.L7.Backends[0].Kind != "http" {
		t.Fatalf("expected kind http, got %s", snap.L7.Backends[0].Kind)
	}
	if snap.L4.Backends[0].Kind != "tcp" {
		t.Fatalf("expected kind tcp, got %s", snap.L4.Backends[0].Kind)
	}
}

func TestDashboardOK(t *testing.T) {
	s := New(proxy.NewHTTPProxy(nil), proxy.NewTCPProxy(nil))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	s.handleDashboard(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if got := rr.Header().Get("Content-Type"); got == "" {
		t.Fatal("missing content-type")
	}
}
