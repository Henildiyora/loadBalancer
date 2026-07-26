// Command loadBalancer runs a learning L4/L7 load balancer in one process:
//
//	mock HTTP backends  → L7 proxy :8080
//	mock TCP backends   → L4 proxy :9000
//	health checker      → marks backends healthy/unhealthy
//	stats + Prometheus  → :9090  (/ , /stats , /metrics)
//
// Selection algorithm (both layers): LB_ALGORITHM=least_conn|round_robin|ip_hash
package main

import (
	"log"
	"os"
	"time"

	"github.com/Henildiyora/loadBalancer/internal/backend"
	"github.com/Henildiyora/loadBalancer/internal/metrics"
	"github.com/Henildiyora/loadBalancer/internal/proxy"
	"github.com/Henildiyora/loadBalancer/internal/stats"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)

	algo, err := proxy.ParseAlgorithm(os.Getenv("LB_ALGORITHM"))
	if err != nil {
		log.Fatalf("LB_ALGORITHM: %v", err)
	}
	log.Printf("Using algorithm %q (set LB_ALGORITHM to change)", algo)

	// -------------------------------------------------------------------------
	// L7: HTTP backends + reverse proxy
	// -------------------------------------------------------------------------
	httpPorts := []int{8081, 8082, 8083}
	httpTargets := make([]*backend.BackendServer, 0, len(httpPorts))
	for _, port := range httpPorts {
		srv := backend.NewBackendServer(port, backend.KindHTTP)
		go srv.Start()
		httpTargets = append(httpTargets, srv)
	}

	httpProxy := proxy.NewHTTPProxy(httpTargets, algo)
	httpProxy.Verbose = false
	go proxy.StartHTTPProxy(":8080", httpProxy)

	// -------------------------------------------------------------------------
	// L4: TCP echo backends + TCP proxy
	// -------------------------------------------------------------------------
	tcpPorts := []int{9001, 9002, 9003}
	tcpTargets := make([]*backend.BackendServer, 0, len(tcpPorts))
	for _, port := range tcpPorts {
		srv := backend.NewBackendServer(port, backend.KindTCP)
		go srv.StartTCP()
		tcpTargets = append(tcpTargets, srv)
	}

	tcpProxy := proxy.NewTCPProxy(tcpTargets, algo)
	go tcpProxy.Start(":9000")

	// -------------------------------------------------------------------------
	// Health checks + Prometheus gauge refresh
	// -------------------------------------------------------------------------
	allBackends := append(append([]*backend.BackendServer{}, httpTargets...), tcpTargets...)
	backend.StartHealthChecker(allBackends, 3*time.Second)

	metrics.StartGaugeUpdater([]metrics.LayerTargets{
		{Layer: "l7", Backends: httpTargets},
		{Layer: "l4", Backends: tcpTargets},
	}, time.Second)

	time.Sleep(200 * time.Millisecond)

	// -------------------------------------------------------------------------
	// Stats dashboard + /metrics
	// -------------------------------------------------------------------------
	statsServer := stats.New(httpProxy, tcpProxy)
	go statsServer.Start(":9090")

	log.Println("Ready:")
	log.Println("  L7 HTTP   → http://localhost:8080")
	log.Println("  L4 TCP    → localhost:9000")
	log.Println("  Dashboard → http://localhost:9090")
	log.Println("  Metrics   → http://localhost:9090/metrics")

	select {}
}
