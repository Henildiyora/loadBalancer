// Package backend provides mock upstream servers used to demo the load balancer.
//
// In a real deployment these would be your app / database processes. Here they
// live in the same binary so `go run ./cmd` is enough to try L4 and L7 routing.
package backend

import (
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

// Kind distinguishes how we health-check and start a backend.
type Kind int

const (
	KindHTTP Kind = iota // L7 mock: HTTP server with / and /health
	KindTCP              // L4 mock: TCP echo server
)

// BackendServer is one upstream target the proxies can route to.
//
// Counters (ActiveConns / TotalReqs) are updated by the proxies via atomics so
// least-connections selection stays race-free under concurrent requests.
type BackendServer struct {
	Port     int
	Addr     string
	Kind     Kind
	MaxConns int64

	// ActiveConns = in-flight sessions/requests (drives least-connections).
	ActiveConns int64
	// TotalReqs = lifetime accept/request count (nice for /stats demos).
	TotalReqs int64

	// healthy is accessed from proxy goroutines AND the health checker, so it
	// must be an atomic — a plain bool would race.
	healthy atomic.Bool
}

// NewBackendServer builds a backend config. Call Start() or StartTCP() to run it.
func NewBackendServer(port int, kind Kind) *BackendServer {
	bs := &BackendServer{
		Port:     port,
		Addr:     fmt.Sprintf("127.0.0.1:%d", port),
		Kind:     kind,
		MaxConns: 100, // soft cap so one node cannot absorb everything
	}
	// Optimistic default: assume healthy until a probe says otherwise.
	bs.healthy.Store(true)
	return bs
}

// SetHealthy updates the health flag (used by probes and dial failures).
func (bs *BackendServer) SetHealthy(v bool) {
	bs.healthy.Store(v)
}

// Healthy reports the last known health status.
func (bs *BackendServer) Healthy() bool {
	return bs.healthy.Load()
}

// Start runs a mock HTTP (L7) backend with artificial latency.
//
// The latency distribution makes least-connections visible: slow requests hold
// ActiveConns longer, so new traffic prefers lighter backends.
func (bs *BackendServer) Start() {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Realistic delay distribution for demo load tests.
		randVal := rand.Float64() // 0.0 to 1.0
		var delay time.Duration

		switch {
		case randVal < 0.80:
			// 80%: Fast (1–50ms)
			delay = time.Duration(rand.IntN(50)+1) * time.Millisecond
		case randVal < 0.95:
			// 15%: Medium (50–200ms)
			delay = time.Duration(rand.IntN(150)+50) * time.Millisecond
		case randVal < 0.99:
			// 4%: Slow (200–500ms)
			delay = time.Duration(rand.IntN(300)+200) * time.Millisecond
		default:
			// 1%: Very slow (500ms–1s)
			delay = time.Duration(rand.IntN(500)+500) * time.Millisecond
		}

		time.Sleep(delay)

		// Response body shows WHICH backend answered — useful when curling the proxy.
		fmt.Fprintf(w, "Hello from Backend on port %d (Delay: %v)", bs.Port, delay)
	})

	// Health endpoint used by the active health checker (GET /health → 200 OK).
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	log.Printf("[Backend HTTP] Starting mock server on %s", bs.Addr)

	server := &http.Server{
		Addr:    bs.Addr,
		Handler: mux,
	}

	// Learning tradeoff: log + mark unhealthy instead of log.Fatalf so one
	// failed bind does not kill the whole demo process.
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		bs.SetHealthy(false)
		log.Printf("[Backend HTTP] Failed on port %d: %v (marked unhealthy)", bs.Port, err)
	}
}

// CheckHealthHTTP probes GET /health and updates Healthy().
//
// Always close the response body — forgetting that leaks file descriptors.
func (bs *BackendServer) CheckHealthHTTP(client *http.Client) {
	url := fmt.Sprintf("http://%s/health", bs.Addr)
	resp, err := client.Get(url)
	if err != nil {
		bs.setHealthTransition(false)
		return
	}
	defer resp.Body.Close()

	ok := resp.StatusCode == http.StatusOK
	bs.setHealthTransition(ok)
}

// CheckHealthTCP probes with a short DialTimeout (can we connect at all?).
//
// Learning note: this is a liveness probe, not a deep protocol check. A real
// DB proxy might run an application-level ping instead.
func (bs *BackendServer) CheckHealthTCP(timeout time.Duration) {
	conn, err := net.DialTimeout("tcp", bs.Addr, timeout)
	if err != nil {
		bs.setHealthTransition(false)
		return
	}
	_ = conn.Close()
	bs.setHealthTransition(true)
}

// setHealthTransition stores health and logs only when the value changes.
// That keeps logs readable during steady healthy/unhealthy periods.
func (bs *BackendServer) setHealthTransition(ok bool) {
	prev := bs.healthy.Swap(ok)
	if prev == ok {
		return
	}
	if ok {
		log.Printf("[Health] Backend %d is HEALTHY", bs.Port)
	} else {
		log.Printf("[Health] Backend %d is UNHEALTHY", bs.Port)
	}
}

// IncrementConns safely bumps active + total counters when a session starts.
func (bs *BackendServer) IncrementConns() {
	atomic.AddInt64(&bs.ActiveConns, 1)
	atomic.AddInt64(&bs.TotalReqs, 1)
}

// DecrementConns drops the in-flight counter when a session/request ends.
func (bs *BackendServer) DecrementConns() {
	atomic.AddInt64(&bs.ActiveConns, -1)
}

// GetConns reads the current in-flight count.
func (bs *BackendServer) GetConns() int64 {
	return atomic.LoadInt64(&bs.ActiveConns)
}

// GetTotalReqs returns lifetime request/session count.
func (bs *BackendServer) GetTotalReqs() int64 {
	return atomic.LoadInt64(&bs.TotalReqs)
}

// CanAcceptConnection is the gate used by both L4 and L7 selectors.
// Example: unhealthy OR ActiveConns >= MaxConns → skip this backend.
func (bs *BackendServer) CanAcceptConnection() bool {
	return bs.Healthy() && bs.GetConns() < bs.MaxConns
}

// StartTCP runs a mock TCP (L4) echo server.
//
// Clients send bytes; we echo them back. Perfect for testing the TCP proxy
// with `nc` or a small dial/write/read script.
func (bs *BackendServer) StartTCP() {
	listener, err := net.Listen("tcp", bs.Addr)
	if err != nil {
		bs.SetHealthy(false)
		log.Printf("[Backend TCP] Failed to start on %s: %v (marked unhealthy)", bs.Addr, err)
		return
	}
	defer listener.Close()

	log.Printf("[Backend TCP] Starting mock echo server on %s", bs.Addr)

	for {
		conn, err := listener.Accept()
		if err != nil {
			log.Printf("[Backend TCP] Accept error on %s: %v", bs.Addr, err)
			continue
		}

		go func(c net.Conn) {
			defer c.Close()

			// Small artificial delay so ActiveConns stay non-zero briefly
			// under load — makes least-connections easier to observe.
			time.Sleep(time.Duration(rand.IntN(100)+10) * time.Millisecond)

			buf := make([]byte, 1024)
			for {
				n, err := c.Read(buf)
				if err != nil {
					return
				}
				if _, err = c.Write(buf[:n]); err != nil {
					return
				}
			}
		}(conn)
	}
}
