// Package proxy — this file is the L7 (HTTP) path.
//
// We use net/http/httputil.ReverseProxy and plug into its Rewrite /
// ModifyResponse / ErrorHandler hooks so we can:
//   1. Choose a backend via the shared Selector (least_conn / round_robin / ip_hash)
//   2. Track ActiveConns for that choice
//   3. Release the counter when the response finishes (or errors)
package proxy

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/Henildiyora/loadBalancer/internal/backend"
	"github.com/Henildiyora/loadBalancer/internal/metrics"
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

// HTTPProxy wraps httputil.ReverseProxy with metrics + shared Selector.
type HTTPProxy struct {
	Proxy    *httputil.ReverseProxy
	selector *Selector
	Verbose  bool // when true, log every backend's ActiveConns per request

	TotalSelections atomic.Int64 // successful backend picks
	NoBackendCount  atomic.Int64 // 503 path
	ErrorCount      atomic.Int64 // dial / upstream failures (502)
}

// NewHTTPProxy builds an L7 reverse proxy using the given selection algorithm.
func NewHTTPProxy(targets []*backend.BackendServer, algo Algorithm) *HTTPProxy {
	sel := NewSelector(targets, algo)
	hp := &HTTPProxy{selector: sel}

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

	algoLabel := string(algo)

	proxy := &httputil.ReverseProxy{
		// Rewrite runs before the outbound request is sent. This is where we
		// pick a backend and rewrite the URL to that backend's address.
		Rewrite: func(pr *httputil.ProxyRequest) {
			if hp.Verbose {
				for _, b := range hp.selector.Targets() {
					log.Printf("[L7 DEBUG] Backend %d: ActiveConns=%d Healthy=%t",
						b.Port, b.GetConns(), b.Healthy())
				}
			}

			clientHost := ClientHostFromHTTP(pr.In.RemoteAddr, pr.In.Header.Get("X-Forwarded-For"))
			chosen := hp.selector.Pick(clientHost)
			if chosen == nil {
				// No capacity: mark context and let Transport return errNoBackend.
				hp.NoBackendCount.Add(1)
				metrics.NoBackendTotal.WithLabelValues("l7", algoLabel).Inc()
				log.Printf("[L7] No healthy backends available → will return 503")
				ctx := context.WithValue(pr.In.Context(), noBackendKey, true)
				pr.Out = pr.Out.WithContext(ctx)
				return
			}

			// 1. Register this in-flight request on the chosen backend.
			chosen.IncrementConns()
			hp.TotalSelections.Add(1)
			metrics.SelectionsTotal.WithLabelValues("l7", algoLabel, strconv.Itoa(chosen.Port)).Inc()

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

			log.Printf("[L7] Route selected (%s) -> Port %d (Active Conns: %d)",
				algoLabel, chosen.Port, chosen.GetConns())
		},

		// ModifyResponse runs after a successful upstream response.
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
			if b, ok := r.Context().Value(backendKey).(*backend.BackendServer); ok {
				b.DecrementConns()
			}

			if errors.Is(err, errNoBackend) || r.Context().Value(noBackendKey) != nil {
				log.Printf("[L7] Returning 503: %v", err)
				http.Error(w, "no healthy backends available", http.StatusServiceUnavailable)
				return
			}

			hp.ErrorCount.Add(1)
			metrics.ErrorsTotal.WithLabelValues("l7").Inc()
			log.Printf("[L7] Upstream error (502): %v", err)
			http.Error(w, "bad gateway", http.StatusBadGateway)
		},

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

// Algorithm returns the configured selection policy.
func (hp *HTTPProxy) Algorithm() Algorithm {
	return hp.selector.Algorithm()
}

// Targets exposes the backend pool for the stats server.
func (hp *HTTPProxy) Targets() []*backend.BackendServer {
	return hp.selector.Targets()
}

// StartHTTPProxy serves the L7 proxy on the given address (e.g. ":8080").
func StartHTTPProxy(addr string, hp *HTTPProxy) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		log.Printf("[L7] Proxying %s %s", r.Method, r.URL.Path)
		hp.Proxy.ServeHTTP(w, r)
	})

	log.Printf("[L7] HTTP proxy (%s) on http://localhost%s", hp.Algorithm(), addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("[L7] Server error: %v", err)
	}
}

// roundTripFunc lets us use a function as http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
