// Package metrics registers Prometheus series for this learning load balancer.
//
// How scraping works (learning mental model):
//
//	Your LB exposes GET /metrics in Prometheus text format.
//	Prometheus pulls (scrapes) that URL every few seconds — it does NOT wait
//	for the LB to push. Grafana then queries Prometheus for graphs.
//
// Labels (dimensions) let you filter: layer=l7|l4, algorithm=..., backend=8081.
// Counters only go up; Gauges can go up and down (active conns, up/down).
package metrics

import (
	"strconv"
	"time"

	"github.com/Henildiyora/loadBalancer/internal/backend"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// SelectionsTotal counts successful backend picks.
	SelectionsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "lb_selections_total",
		Help: "Successful backend selections by the load balancer",
	}, []string{"layer", "algorithm", "backend"})

	// NoBackendTotal counts times no healthy/under-capacity backend existed.
	NoBackendTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "lb_no_backend_total",
		Help: "Requests/connections rejected because no backend could accept",
	}, []string{"layer", "algorithm"})

	// DialFailuresTotal counts L4 dial errors to backends.
	DialFailuresTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "lb_dial_failures_total",
		Help: "Failed dials from the proxy to a backend",
	}, []string{"layer"})

	// ErrorsTotal counts L7 upstream/proxy errors that become 502.
	ErrorsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "lb_errors_total",
		Help: "Proxy errors returned to clients (e.g. HTTP 502)",
	}, []string{"layer"})

	// ActiveConnections is the current in-flight count per backend.
	ActiveConnections = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "lb_active_connections",
		Help: "In-flight connections/requests per backend",
	}, []string{"layer", "backend"})

	// BackendUp is 1 if healthy, 0 otherwise.
	BackendUp = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "lb_backend_up",
		Help: "Backend health from the active checker (1=up, 0=down)",
	}, []string{"layer", "backend"})
)

// LayerTargets pairs a Prometheus layer label with a backend pool.
type LayerTargets struct {
	Layer    string // "l7" or "l4"
	Backends []*backend.BackendServer
}

// StartGaugeUpdater periodically copies ActiveConns / Healthy into gauges.
// Call once from main with both HTTP and TCP pools.
func StartGaugeUpdater(layers []LayerTargets, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			refreshGauges(layers)
			<-ticker.C
		}
	}()
}

func refreshGauges(layers []LayerTargets) {
	for _, layer := range layers {
		for _, b := range layer.Backends {
			port := strconv.Itoa(b.Port)
			ActiveConnections.WithLabelValues(layer.Layer, port).Set(float64(b.GetConns()))
			up := 0.0
			if b.Healthy() {
				up = 1
			}
			BackendUp.WithLabelValues(layer.Layer, port).Set(up)
		}
	}
}
