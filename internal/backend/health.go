package backend

import (
	"log"
	"net/http"
	"time"
)

// StartHealthChecker periodically probes every backend and updates Healthy().
//
// Why active checks?
//   Proxies only see failures on the request path (dial errors, timeouts).
//   A background probe notices dead backends even when traffic is quiet, so
//   the next real client is less likely to hit a bad node.
//
// Interval tradeoff (learning project):
//   ~2–5s is snappy for demos. Production often uses longer intervals plus
//   failure thresholds (e.g. 3 fails → unhealthy) to avoid flapping.
//
// Call once from main; it runs forever in its own goroutine.
func StartHealthChecker(backends []*BackendServer, interval time.Duration) {
	// Shared HTTP client with a short timeout so a hung backend cannot block
	// the whole check loop.
	client := &http.Client{Timeout: 2 * time.Second}
	tcpTimeout := 2 * time.Second

	log.Printf("[Health] Checker started (interval=%s, backends=%d)", interval, len(backends))

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		// Run once immediately so we do not wait a full interval at startup.
		probeAll(backends, client, tcpTimeout)

		for range ticker.C {
			probeAll(backends, client, tcpTimeout)
		}
	}()
}

func probeAll(backends []*BackendServer, client *http.Client, tcpTimeout time.Duration) {
	for _, b := range backends {
		switch b.Kind {
		case KindHTTP:
			b.CheckHealthHTTP(client)
		case KindTCP:
			b.CheckHealthTCP(tcpTimeout)
		}
	}
}
