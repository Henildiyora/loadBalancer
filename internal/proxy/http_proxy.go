// Package proxy — this file is the L7 (HTTP) path.
//
// We use net/http/httputil.ReverseProxy and plug into its Rewrite /
// ModifyResponse / ErrorHandler hooks so we can:
//   1. Choose a backend with least-connections
//   2. Track ActiveConns for that choice
//   3. Release the counter when the response finishes (or errors)
package proxy

import (
	"context"
	"errors"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Henildiyora/loadBalancer/internal/backend"
)

// Context keys carry proxy state along one request's lifetime.
type contextKey int

const (
	// backendKey stores *backend.BackendServer so ModifyResponse / ErrorHandler
	// know which counter to decrement.
	backendKey contextKey = iota
	// noBackendKey marks "selection failed" so Transport returns errNoBackend
	// and ErrorHandler can write HTTP 503 instead of a confusing dial error.
	noBackendKey
)

// errNoBackend is returned by our Transport when Rewrite found no capacity.
var errNoBackend = errors.New("no healthy backends available")

// ProxyState holds least-connections selection cache for the L7 proxy.
//
// Cache idea: if the last backend we picked is still close to the last known
// global minimum (within cacheThreshold), reuse it and skip a full scan.
// Learning caveat: globalMinConns can go stale as connections finish — that is
// OK for a demo; production balancers recompute more carefully.
type ProxyState struct {
	targets        []*backend.BackendServer
	lastSelected   *backend.BackendServer
	globalMinConns int64
	mu             sync.Mutex
	cacheThreshold int64
}

// HTTPProxy wraps httputil.ReverseProxy with metrics + our selection state.
type HTTPProxy struct {
	Proxy   *httputil.ReverseProxy
	state   *ProxyState
	Verbose bool // when true, log every backend's ActiveConns per request

	TotalSelections atomic.Int64 // successful backend picks
	NoBackendCount  atomic.Int64 // 503 path
	ErrorCount      atomic.Int64 // dial / upstream failures (502)
}

// NewHTTPProxy builds an L7 least-connections reverse proxy.
func NewHTTPProxy(targets []*backend.BackendServer) *HTTPProxy {
	state := &ProxyState{
		targets:        targets,
		globalMinConns: math.MaxInt64,
		cacheThreshold: 2, // reuse cache if conns <= min + 2
	}

	hp := &HTTPProxy{state: state}

	// Base transport with pooling — ReverseProxy reuses idle connections to backends.
	baseTransport := &http.Transport{
		MaxIdleConns:          1000,
		MaxIdleConnsPerHost:   100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
	}

	proxy := &httputil.ReverseProxy{
		// Rewrite runs before the outbound request is sent. This is where we
		// pick a backend and rewrite the URL to that backend's address.
		Rewrite: func(pr *httputil.ProxyRequest) {
			state.mu.Lock()
			defer state.mu.Unlock()

			if hp.Verbose {
				for _, b := range state.targets {
					log.Printf("[L7 DEBUG] Backend %d: ActiveConns=%d Healthy=%t",
						b.Port, b.GetConns(), b.Healthy())
				}
			}

			chosen := selectHTTPBackend(state)
			if chosen == nil {
				// No capacity: mark context and let Transport return errNoBackend.
				hp.NoBackendCount.Add(1)
				log.Printf("[L7] No healthy backends available → will return 503")
				ctx := context.WithValue(pr.In.Context(), noBackendKey, true)
				pr.Out = pr.Out.WithContext(ctx)
				return
			}

			// 1. Register this in-flight request on the chosen backend.
			//    Example: ActiveConns 2 → 3
			chosen.IncrementConns()
			hp.TotalSelections.Add(1)

			// 2. Point the outbound request at http://127.0.0.1:<port>/...
			targetURL, err := url.Parse("http://" + chosen.Addr)
			if err != nil {
				log.Printf("[L7] Bad backend URL for port %d: %v", chosen.Port, err)
				chosen.DecrementConns()
				ctx := context.WithValue(pr.In.Context(), noBackendKey, true)
				pr.Out = pr.Out.WithContext(ctx)
				return
			}
			pr.SetURL(targetURL)

			// 3. Host header should match the backend (some apps care).
			pr.Out.Header.Set("Host", targetURL.Host)

			// 4. X-Forwarded-* so the backend can see the original client.
			pr.SetXForwarded()

			// 5. Stash backend in context for ModifyResponse / ErrorHandler.
			ctx := context.WithValue(pr.In.Context(), backendKey, chosen)
			pr.Out = pr.Out.WithContext(ctx)

			log.Printf("[L7] Route selected -> Port %d (Active Conns: %d)",
				chosen.Port, chosen.GetConns())
		},

		// ModifyResponse runs after a successful upstream response.
		// Decrement here so ActiveConns reflects "still processing" accurately.
		ModifyResponse: func(r *http.Response) error {
			if b, ok := r.Request.Context().Value(backendKey).(*backend.BackendServer); ok {
				b.DecrementConns()
				if hp.Verbose {
					log.Printf("[L7 DEBUG] Decremented backend %d (ActiveConns: %d)",
						b.Port, b.GetConns())
				}
			}
			return nil
		},

		// ErrorHandler runs when Transport fails OR we inject errNoBackend.
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// Always release the counter if we had already incremented.
			if b, ok := r.Context().Value(backendKey).(*backend.BackendServer); ok {
				b.DecrementConns()
			}

			if errors.Is(err, errNoBackend) || r.Context().Value(noBackendKey) != nil {
				log.Printf("[L7] Returning 503: %v", err)
				http.Error(w, "no healthy backends available", http.StatusServiceUnavailable)
				return
			}

			hp.ErrorCount.Add(1)
			log.Printf("[L7] Upstream error (502): %v", err)
			http.Error(w, "bad gateway", http.StatusBadGateway)
		},

		// Custom RoundTrip: short-circuit when Rewrite marked noBackendKey.
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Context().Value(noBackendKey) != nil {
				return nil, errNoBackend
			}
			return baseTransport.RoundTrip(req)
		}),
	}

	hp.Proxy = proxy
	return hp
}

// selectHTTPBackend implements least-connections (+ optional cache).
// Caller must hold state.mu.
func selectHTTPBackend(state *ProxyState) *backend.BackendServer {
	// Fast path: reuse lastSelected while it is still near the cached minimum.
	if state.lastSelected != nil && state.lastSelected.CanAcceptConnection() {
		current := state.lastSelected.GetConns()
		if current <= state.globalMinConns+state.cacheThreshold {
			return state.lastSelected
		}
	}

	// Slow path: scan for the true least-loaded healthy backend.
	// Example: conns [5, 2, 8] → pick index with 2.
	var chosen *backend.BackendServer
	var minConns int64 = math.MaxInt64

	for _, b := range state.targets {
		if !b.CanAcceptConnection() {
			continue
		}
		current := b.GetConns()
		if current < minConns {
			minConns = current
			chosen = b
		}
	}

	if chosen == nil {
		return nil
	}

	state.lastSelected = chosen
	state.globalMinConns = minConns
	return chosen
}

// Targets exposes the backend pool for the stats server.
func (hp *HTTPProxy) Targets() []*backend.BackendServer {
	return hp.state.targets
}

// StartHTTPProxy serves the L7 proxy on the given address (e.g. ":8080").
func StartHTTPProxy(addr string, hp *HTTPProxy) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		log.Printf("[L7] Proxying %s %s", r.Method, r.URL.Path)
		hp.Proxy.ServeHTTP(w, r)
	})

	log.Printf("[L7] Least-connections HTTP proxy on http://localhost%s", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("[L7] Server error: %v", err)
	}
}

// roundTripFunc lets us use a function as http.RoundTripper (keeps Transport hook small).
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// ---- Backward-compatible aliases (older main / tests may use these names) ----

// NewReverseProxy is an alias for NewHTTPProxy().Proxy for simple call sites.
// Prefer NewHTTPProxy when you need metrics.
func NewReverseProxy(targets []*backend.BackendServer) *httputil.ReverseProxy {
	return NewHTTPProxy(targets).Proxy
}

// StartProxy is an alias that wraps a bare ReverseProxy (no metrics).
func StartProxy(port string, p *httputil.ReverseProxy) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p.ServeHTTP(w, r)
	})
	log.Printf("[L7] Reverse proxy on http://localhost%s", port)
	if err := http.ListenAndServe(port, mux); err != nil {
		log.Fatalf("[L7] Server error: %v", err)
	}
}
