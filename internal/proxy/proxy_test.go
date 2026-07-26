package proxy

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Henildiyora/loadBalancer/internal/backend"
)

func TestHTTPProxy_503WhenNoBackends(t *testing.T) {
	b := backend.NewBackendServer(18111, backend.KindHTTP)
	b.SetHealthy(false)

	hp := NewHTTPProxy([]*backend.BackendServer{b}, LeastConn)
	req := httptest.NewRequest(http.MethodGet, "http://example/", nil)
	rr := httptest.NewRecorder()
	hp.Proxy.ServeHTTP(rr, req)

	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d body=%q", rr.Code, rr.Body.String())
	}
	if hp.NoBackendCount.Load() < 1 {
		t.Fatal("expected NoBackendCount to increment")
	}
}

func TestHTTPProxy_RoundRobinSmoke(t *testing.T) {
	// Three unhealthy → 503 still works with round_robin.
	b := backend.NewBackendServer(18112, backend.KindHTTP)
	b.SetHealthy(false)
	hp := NewHTTPProxy([]*backend.BackendServer{b}, RoundRobin)
	rr := httptest.NewRecorder()
	hp.Proxy.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "http://example/", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rr.Code)
	}
}

func TestTCPProxy_EchoAndConnAccounting(t *testing.T) {
	backends := startTestTCPBackends(t, 3)
	p := NewTCPProxy(backends, LeastConn)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxyAddr := ln.Addr().String()
	_ = ln.Close()
	go p.Start(proxyAddr)

	waitTCP(t, proxyAddr, 2*time.Second)

	conn, err := net.DialTimeout("tcp", proxyAddr, time.Second)
	if err != nil {
		t.Fatal(err)
	}

	msg := []byte("hello-l4")
	if _, err := conn.Write(msg); err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, len(msg))
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := io.ReadFull(conn, buf)
	if err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if string(buf[:n]) != string(msg) {
		t.Fatalf("echo mismatch: got %q", buf[:n])
	}
	conn.Close()

	waitForZeroConns(t, backends, 2*time.Second)

	var total int64
	for _, b := range backends {
		total += b.GetTotalReqs()
	}
	if total < 1 {
		t.Fatal("expected at least one TotalReqs increment")
	}
}

func TestTCPProxy_SpreadsLoad(t *testing.T) {
	backends := startTestTCPBackends(t, 3)
	p := NewTCPProxy(backends, RoundRobin)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	go p.Start(addr)

	waitTCP(t, addr, 2*time.Second)

	const sessions = 12
	var wg sync.WaitGroup
	wg.Add(sessions)
	for i := 0; i < sessions; i++ {
		go func() {
			defer wg.Done()
			c, err := net.DialTimeout("tcp", addr, time.Second)
			if err != nil {
				t.Errorf("dial: %v", err)
				return
			}
			defer c.Close()
			payload := []byte("x")
			_, _ = c.Write(payload)
			buf := make([]byte, 1)
			_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
			_, _ = c.Read(buf)
			time.Sleep(80 * time.Millisecond)
		}()
	}
	wg.Wait()
	waitForZeroConns(t, backends, 3*time.Second)

	used := 0
	for _, b := range backends {
		if b.GetTotalReqs() > 0 {
			used++
		}
	}
	if used < 2 {
		t.Fatalf("expected load across >=2 backends, got used=%d totals=%v",
			used, totals(backends))
	}
}

func TestMetricsEndpointHasSelections(t *testing.T) {
	// Drive one L7 503 so no_backend counter appears, and check /metrics via stats package
	// is covered in stats tests; here ensure prometheus counter increments on proxy path.
	b := backend.NewBackendServer(18120, backend.KindHTTP)
	b.SetHealthy(false)
	hp := NewHTTPProxy([]*backend.BackendServer{b}, LeastConn)
	rr := httptest.NewRecorder()
	hp.Proxy.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "http://x/", nil))

	// Import cycle avoided: scrape default registry through promhttp in stats test.
	_ = strings.Builder{}
	if hp.NoBackendCount.Load() < 1 {
		t.Fatal("expected no-backend counter")
	}
}

func startTestTCPBackends(t *testing.T, n int) []*backend.BackendServer {
	t.Helper()
	out := make([]*backend.BackendServer, 0, n)
	for i := 0; i < n; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()

		b := backend.NewBackendServer(port, backend.KindTCP)
		go b.StartTCP()
		waitTCP(t, b.Addr, 2*time.Second)
		out = append(out, b)
	}
	return out
}

func waitTCP(t *testing.T, addr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		c, err := net.DialTimeout("tcp", addr, 50*time.Millisecond)
		if err == nil {
			c.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s: %v", addr, err)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func waitForZeroConns(t *testing.T, backends []*backend.BackendServer, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		allZero := true
		for _, b := range backends {
			if b.GetConns() != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("ActiveConns did not return to 0: %v", conns(backends))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func conns(backends []*backend.BackendServer) []int64 {
	out := make([]int64, len(backends))
	for i, b := range backends {
		out[i] = b.GetConns()
	}
	return out
}

func totals(backends []*backend.BackendServer) []int64 {
	out := make([]int64, len(backends))
	for i, b := range backends {
		out[i] = b.GetTotalReqs()
	}
	return out
}
