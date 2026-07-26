// Command loadBalancer runs a learning L4/L7 load balancer in one process:
//
//	mock HTTP backends  → L7 proxy :8080
//	mock TCP backends   → L4 proxy :9000
//	health checker      → marks backends healthy/unhealthy
//	stats dashboard     → :9090  (JSON at /stats)
//
// This is intentionally a demo, not production infrastructure.
package main

import (
	"log"
	"time"

	"github.com/Henildiyora/loadBalancer/internal/backend"
	"github.com/Henildiyora/loadBalancer/internal/proxy"
	"github.com/Henildiyora/loadBalancer/internal/stats"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)

	// -------------------------------------------------------------------------
	// L7: HTTP backends + least-connections reverse proxy
	// -------------------------------------------------------------------------
	httpPorts := []int{8081, 8082, 8083}
	httpTargets := make([]*backend.BackendServer, 0, len(httpPorts))
	for _, port := range httpPorts {
		srv := backend.NewBackendServer(port, backend.KindHTTP)
		go srv.Start()
		httpTargets = append(httpTargets, srv)
	}

	httpProxy := proxy.NewHTTPProxy(httpTargets)
	// Set true while debugging selection; false keeps logs readable under load.
	httpProxy.Verbose = false
	go proxy.StartHTTPProxy(":8080", httpProxy)

	// -------------------------------------------------------------------------
	// L4: TCP echo backends + least-connections TCP proxy
	// -------------------------------------------------------------------------
	tcpPorts := []int{9001, 9002, 9003}
	tcpTargets := make([]*backend.BackendServer, 0, len(tcpPorts))
	for _, port := range tcpPorts {
		srv := backend.NewBackendServer(port, backend.KindTCP)
		go srv.StartTCP()
		tcpTargets = append(tcpTargets, srv)
	}

	tcpProxy := proxy.NewTCPProxy(tcpTargets)
	go tcpProxy.Start(":9000")

	// -------------------------------------------------------------------------
	// Active health checks (HTTP GET /health, TCP dial)
	// Interval ~3s: snappy for demos; production usually slower + hysteresis.
	// -------------------------------------------------------------------------
	allBackends := append(append([]*backend.BackendServer{}, httpTargets...), tcpTargets...)
	backend.StartHealthChecker(allBackends, 3*time.Second)

	// Give listeners a moment to bind before we advertise ready.
	time.Sleep(200 * time.Millisecond)

	// -------------------------------------------------------------------------
	// Stats / dashboard on a separate admin port
	// -------------------------------------------------------------------------
	statsServer := stats.New(httpProxy, tcpProxy)
	go statsServer.Start(":9090")

	log.Println("Ready:")
	log.Println("  L7 HTTP  → http://localhost:8080")
	log.Println("  L4 TCP   → localhost:9000")
	log.Println("  Dashboard→ http://localhost:9090")

	// Block forever; all work happens in goroutines.
	select {}
}
