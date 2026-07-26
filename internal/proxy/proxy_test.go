package proxy

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Henildiyora/loadBalancer/internal/backend"
)

// TestSelectHTTPBackend_LeastConnections verifies the full-scan path picks
// the backend with the fewest ActiveConns and skips unhealthy / saturated ones.
func TestSelectHTTPBackend_LeastConnections(t *testing.T) {
	b1 := backend.NewBackendServer(18081, backend.KindHTTP)
	b2 := backend.NewBackendServer(18082, backend.KindHTTP)
	b3 := backend.NewBackendServer(18083, backend.KindHTTP)

	// Simulate load: b2 is lightest among healthy backends.
	b1.IncrementConns()
	b1.IncrementConns()
	b1.IncrementConns() // 3
	b2.IncrementConns() // 1
	b3.IncrementConns()
	b3.IncrementConns() // 2

	state := &ProxyState{
		targets:        []*backend.BackendServer{b1, b2, b3},
		globalMinConns: 1 << 62,
		cacheThreshold: 2,
	}

	chosen := selectHTTPBackend(state)
	if chosen != b2 {
		t.Fatalf("expected backend :18082, got :%d", chosen.Port)
	}
}

func TestSelectHTTPBackend_SkipsUnhealthyAndMaxed(t *testing.T) {
	b1 := backend.NewBackendServer(18091, backend.KindHTTP)
	b2 := backend.NewBackendServer(18092, backend.KindHTTP)
	b3 := backend.NewBackendServer(18093, backend.KindHTTP)

	b1.SetHealthy(false) // unhealthy → skip
	b2.MaxConns = 1
	b2.IncrementConns() // at capacity → skip
	// b3 is healthy with 0 conns → must win

	state := &ProxyState{
		targets:        []*backend.BackendServer{b1, b2, b3},
		globalMinConns: 1 << 62,
		cacheThreshold: 2,
	}

	chosen := selectHTTPBackend(state)
	if chosen != b3 {
		t.Fatalf("expected backend :18093, got %#v", chosen)
	}
}

func TestSelectHTTPBackend_NoneAvailable(t *testing.T) {
	b1 := backend.NewBackendServer(18101, backend.KindHTTP)
	b1.SetHealthy(false)

	state := &ProxyState{
		targets:        []*backend.BackendServer{b1},
		globalMinConns: 1 << 62,
		cacheThreshold: 2,
	}

	if selectHTTPBackend(state) != nil {
		t.Fatal("expected nil when no backends can accept")
	}
}

// TestHTTPProxy_503WhenNoBackends hits the Rewrite → Transport → ErrorHandler path.
func TestHTTPProxy_503WhenNoBackends(t *testing.T) {
	b := backend.NewBackendServer(18111, backend.KindHTTP)
	b.SetHealthy(false)

	hp := NewHTTPProxy([]*backend.BackendServer{b})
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

// TestTCPProxy_EchoAndConnAccounting dials through the L4 proxy, checks echo,
// and asserts ActiveConns return to zero after the session ends.
func TestTCPProxy_EchoAndConnAccounting(t *testing.T) {
	backends := startTestTCPBackends(t, 3)
	p := NewTCPProxy(backends)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxyAddr := ln.Addr().String()
	_ = ln.Close() // Start will bind again; use a free port we just discovered
	// Re-listen inside Start — race possible; bind Start on :0 via helper instead.
	go p.Start(proxyAddr)

	// Wait until the proxy is accepting.
	deadline := time.Now().Add(2 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", proxyAddr, 50*time.Millisecond)
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("proxy did not start on %s: %v", proxyAddr, err)
		}
		time.Sleep(20 * time.Millisecond)
	}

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

	// ActiveConns should drain shortly after close.
	waitForZeroConns(t, backends, 2*time.Second)

	var total int64
	for _, b := range backends {
		total += b.GetTotalReqs()
	}
	if total < 1 {
		t.Fatal("expected at least one TotalReqs increment")
	}
}

// TestTCPProxy_SpreadsLoad opens several concurrent sessions and checks that
// more than one backend receives traffic (least-conn should spread).
func TestTCPProxy_SpreadsLoad(t *testing.T) {
	backends := startTestTCPBackends(t, 3)
	p := NewTCPProxy(backends)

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
			// Hold the connection briefly so ActiveConns overlap.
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
		t.Fatalf("expected load across >=2 backends, got distribution used=%d totals=%v",
			used, totals(backends))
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
