// Package stats serves a tiny admin HTTP server for demos and the GitHub README.
//
//	GET /stats     → JSON snapshot of L4 + L7 backends and proxy counters
//	GET /metrics   → Prometheus scrape endpoint
//	GET /          → simple HTML dashboard that polls /stats every second
//
// Listening on a separate port (:9090) keeps admin traffic off the data path.
package stats

import (
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/Henildiyora/loadBalancer/internal/backend"
	"github.com/Henildiyora/loadBalancer/internal/proxy"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Snapshot is the JSON shape returned by GET /stats.
type Snapshot struct {
	GeneratedAt string        `json:"generatedAt"`
	Algorithm   string        `json:"algorithm"` // shared LB_ALGORITHM for L4+L7
	L7          LayerSnapshot `json:"l7"`
	L4          LayerSnapshot `json:"l4"`
}

// LayerSnapshot groups one proxy layer (HTTP or TCP).
type LayerSnapshot struct {
	Proxy    ProxyMetrics     `json:"proxy"`
	Backends []BackendMetrics `json:"backends"`
}

// ProxyMetrics are load-balancer-level counters (not per-backend).
type ProxyMetrics struct {
	TotalSelections int64 `json:"totalSelections"`
	DialFailures    int64 `json:"dialFailures"`
	NoBackendCount  int64 `json:"noBackendCount"`
	ErrorCount      int64 `json:"errorCount"`
}

// BackendMetrics is one upstream row in the dashboard.
type BackendMetrics struct {
	Port        int    `json:"port"`
	Addr        string `json:"addr"`
	Kind        string `json:"kind"`
	Healthy     bool   `json:"healthy"`
	ActiveConns int64  `json:"activeConns"`
	TotalReqs   int64  `json:"totalReqs"`
	MaxConns    int64  `json:"maxConns"`
}

// Server holds references to both proxies so it can build a live snapshot.
type Server struct {
	HTTP *proxy.HTTPProxy
	TCP  *proxy.TCPProxy
}

// New creates a stats Server bound to the running proxies.
func New(httpProxy *proxy.HTTPProxy, tcpProxy *proxy.TCPProxy) *Server {
	return &Server{HTTP: httpProxy, TCP: tcpProxy}
}

// Start listens on addr (e.g. ":9090") until the process exits.
func (s *Server) Start(addr string) {
	mux := http.NewServeMux()
	mux.HandleFunc("/stats", s.handleStats)
	mux.HandleFunc("/", s.handleDashboard)
	// Prometheus text exposition — scraped by Prometheus, not by browsers usually.
	mux.Handle("/metrics", promhttp.Handler())

	log.Printf("[Stats] Dashboard http://localhost%s  |  /stats  |  /metrics", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("[Stats] Server error: %v", err)
	}
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	snap := s.buildSnapshot()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(snap); err != nil {
		log.Printf("[Stats] encode error: %v", err)
	}
}

func (s *Server) buildSnapshot() Snapshot {
	return Snapshot{
		GeneratedAt: time.Now().Format(time.RFC3339),
		Algorithm:   string(s.HTTP.Algorithm()),
		L7: LayerSnapshot{
			Proxy: ProxyMetrics{
				TotalSelections: s.HTTP.TotalSelections.Load(),
				NoBackendCount:  s.HTTP.NoBackendCount.Load(),
				ErrorCount:      s.HTTP.ErrorCount.Load(),
			},
			Backends: collectBackends(s.HTTP.Targets()),
		},
		L4: LayerSnapshot{
			Proxy: ProxyMetrics{
				TotalSelections: s.TCP.TotalSelections.Load(),
				DialFailures:    s.TCP.DialFailures.Load(),
				NoBackendCount:  s.TCP.NoBackendCount.Load(),
			},
			Backends: collectBackends(s.TCP.Targets()),
		},
	}
}

func collectBackends(list []*backend.BackendServer) []BackendMetrics {
	out := make([]BackendMetrics, 0, len(list))
	for _, b := range list {
		kind := "http"
		if b.Kind == backend.KindTCP {
			kind = "tcp"
		}
		out = append(out, BackendMetrics{
			Port:        b.Port,
			Addr:        b.Addr,
			Kind:        kind,
			Healthy:     b.Healthy(),
			ActiveConns: b.GetConns(),
			TotalReqs:   b.GetTotalReqs(),
			MaxConns:    b.MaxConns,
		})
	}
	return out
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(dashboardHTML))
}

const dashboardHTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>Load Balancer Stats</title>
  <style>
    :root {
      --bg: #0f1419;
      --panel: #1a2332;
      --text: #e7ecf3;
      --muted: #8b9bb4;
      --ok: #3ecf8e;
      --bad: #f07178;
      --bar: #5b8def;
      --accent: #c9d1d9;
    }
    * { box-sizing: border-box; }
    body {
      margin: 0;
      font-family: "IBM Plex Mono", "SF Mono", Menlo, Consolas, monospace;
      background: var(--bg);
      color: var(--text);
      padding: 1.5rem;
      line-height: 1.45;
    }
    h1 { font-size: 1.25rem; font-weight: 600; margin: 0 0 0.25rem; }
    .sub { color: var(--muted); font-size: 0.85rem; margin-bottom: 0.75rem; }
    .algo {
      display: inline-block;
      margin-bottom: 1.25rem;
      padding: 0.2rem 0.55rem;
      border: 1px solid #2a3548;
      border-radius: 4px;
      color: var(--accent);
      font-size: 0.85rem;
    }
    .grid { display: grid; gap: 1.25rem; grid-template-columns: 1fr 1fr; }
    @media (max-width: 800px) { .grid { grid-template-columns: 1fr; } }
    section {
      background: var(--panel);
      border: 1px solid #2a3548;
      border-radius: 8px;
      padding: 1rem 1.15rem;
    }
    h2 { font-size: 1rem; margin: 0 0 0.75rem; color: var(--accent); }
    .meta { color: var(--muted); font-size: 0.75rem; margin-bottom: 0.75rem; }
    .row { margin-bottom: 0.85rem; }
    .label { display: flex; justify-content: space-between; font-size: 0.8rem; margin-bottom: 0.25rem; }
    .bar-bg { background: #0d1218; height: 10px; border-radius: 4px; overflow: hidden; }
    .bar { height: 100%; background: var(--bar); width: 0; transition: width 0.3s ease; }
    .pill {
      display: inline-block;
      padding: 0.1rem 0.45rem;
      border-radius: 3px;
      font-size: 0.7rem;
    }
    .pill.ok { background: rgba(62,207,142,0.15); color: var(--ok); }
    .pill.bad { background: rgba(240,113,120,0.15); color: var(--bad); }
    a { color: var(--bar); }
  </style>
</head>
<body>
  <h1>Load Balancer — Live Stats</h1>
  <p class="sub">Polling <code>/stats</code> every 1s · also <a href="/metrics">/metrics</a> for Prometheus</p>
  <div class="algo" id="algo">algorithm: —</div>
  <p class="sub" id="ts">—</p>
  <div class="grid">
    <section>
      <h2>L7 HTTP Proxy (:8080)</h2>
      <div class="meta" id="l7-proxy"></div>
      <div id="l7-backends"></div>
    </section>
    <section>
      <h2>L4 TCP Proxy (:9000)</h2>
      <div class="meta" id="l4-proxy"></div>
      <div id="l4-backends"></div>
    </section>
  </div>
  <script>
    function renderLayer(proxyEl, backendsEl, layer) {
      const p = layer.proxy;
      proxyEl.textContent =
        "selections=" + p.totalSelections +
        "  noBackend=" + p.noBackendCount +
        "  dialFail=" + (p.dialFailures || 0) +
        "  errors=" + (p.errorCount || 0);

      const maxActive = Math.max(1, ...layer.backends.map(b => b.activeConns));
      backendsEl.innerHTML = layer.backends.map(b => {
        const pct = Math.round((b.activeConns / maxActive) * 100);
        const health = b.healthy
          ? '<span class="pill ok">healthy</span>'
          : '<span class="pill bad">unhealthy</span>';
        return '<div class="row">' +
          '<div class="label"><span>:' + b.port + ' ' + health +
          '</span><span>active=' + b.activeConns + ' total=' + b.totalReqs + '</span></div>' +
          '<div class="bar-bg"><div class="bar" style="width:' + pct + '%"></div></div>' +
          '</div>';
      }).join("");
    }

    async function tick() {
      try {
        const res = await fetch("/stats");
        const data = await res.json();
        document.getElementById("algo").textContent = "algorithm: " + (data.algorithm || "—");
        document.getElementById("ts").textContent = "Updated " + data.generatedAt;
        renderLayer(
          document.getElementById("l7-proxy"),
          document.getElementById("l7-backends"),
          data.l7
        );
        renderLayer(
          document.getElementById("l4-proxy"),
          document.getElementById("l4-backends"),
          data.l4
        );
      } catch (e) {
        document.getElementById("ts").textContent = "Error fetching /stats: " + e;
      }
    }
    tick();
    setInterval(tick, 1000);
  </script>
</body>
</html>
`
