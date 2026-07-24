package proxy

import (
	"context"
	"log"
	"math"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"

	"github.com/Henildiyora/loadBalancer/internal/backend"
)

// Context key used to carry the selected server along the proxy lifecycle
type contextKey int

const backendKey contextKey = iota

type ProxyState struct {
	targets      []*backend.BackendServer
	lastSelected *backend.BackendServer // Cache the last selected backend
	lastMinConns int64                  // Cache the last minimum connections
	mu           sync.Mutex             // Protect the cache
}

func NewReverseProxy(targets []*backend.BackendServer) *httputil.ReverseProxy {

	state := &ProxyState{
		targets: targets,
	}

	// Create the reverse proxy using the Rewrite hook
	proxy := &httputil.ReverseProxy{

		Rewrite: func(pr *httputil.ProxyRequest) {

			state.mu.Lock()
			defer state.mu.Unlock()

			// If we have a cached backend and its connections haven't changed much, use it
			if state.lastSelected != nil && state.lastSelected.IsHealthy {
				currentConns := state.lastSelected.GetConns()
				if currentConns <= state.lastMinConns+1 { // Allow slight deviation

					// 1.
					// Scan our array pools to find the least loaded backend server
					// Find least loaded backend
					chosenBackend := state.lastSelected
					chosenBackend.IncrementConns()
					state.lastMinConns = currentConns + 1
					defer chosenBackend.DecrementConns()

					// 2.
					// Set up the request to forward to the chosen backend
					targetURL, _ := url.Parse("http://" + chosenBackend.Addr) // e.g., "http://127.0.0.1:8082"

					// Forward the request to this URL
					pr.SetURL(targetURL)

					// Update the host handler to match the target backend
					// Set the Host header
					pr.Out.Header.Set("Host", targetURL.Host)

					// Standeread X-forwarded-for hearders for the backend
					// X-Forwarded-For preserves the original client IP
					pr.SetXForwarded()

					// 3.
					// Inject our backend reference into request context so downstream hooks can read it
					// Store the chosen backend in the request context
					ctx := context.WithValue(pr.In.Context(), backendKey, chosenBackend)
					pr.Out = pr.Out.WithContext(ctx) // Pass the context to the outgoing request

					// 4.
					// Log the routing decision
					log.Printf("[Proxy Log] Route selected -> Port %d (Active Conns: %d)", chosenBackend.Port, chosenBackend.GetConns())

					return
				}
			}

			// Otherwise, find the least loaded backend
			var chosenBackend *backend.BackendServer
			var minConns int64 = math.MaxInt64

			// Loop thriugh all target backends
			for _, b := range targets {

				// Skipping the unhealthy backends or at max connections
				if !b.IsHealthy || !b.CanAcceptConnection() {
					continue
				}

				currentConns := b.GetConns() // Get the current connections
				if currentConns < minConns { // if the backends has fewer connections ...
					minConns = currentConns // Update the minimum
					chosenBackend = b       // pick this backend
				}
				// Example: If backends have [5, 2, 8] connections, `chosenBackend` will be the one with 2.
			}

			// If no backends are available, return 503
			if chosenBackend == nil {
				log.Printf("[Proxy Error] No healthy backends available")
				return
			}

			// Update cache
			state.lastSelected = chosenBackend
			state.lastMinConns = minConns

			// Increment the connection counter for the chosen
			// Safely register this connection to our picked server node
			chosenBackend.IncrementConns() // Atomically increment: e.g., 2 → 3
			defer chosenBackend.DecrementConns()

			targetURL, _ := url.Parse("http://" + chosenBackend.Addr)

			pr.SetURL(targetURL)
			pr.Out.Header.Set("Host", targetURL.Host)
			pr.SetXForwarded()

			ctx := context.WithValue(pr.In.Context(), backendKey, chosenBackend)
			pr.Out = pr.Out.WithContext(ctx)

			log.Printf("[Proxy Log] Route selected -> Port %d (Active Conns: %d)", chosenBackend.Port, chosenBackend.GetConns())

		},

		ModifyResponse: func(r *http.Response) error {
			if b, ok := r.Request.Context().Value(backendKey).(*backend.BackendServer); ok {
				b.DecrementConns()
				log.Printf("[DEBUG] Decremented Backend %d (ActiveConns: %d)",
					b.Port, b.GetConns())
			}
			return nil
		},

		// Decrement the counter if the backend fails
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("[Proxy Error] Communication failed: %v", err)
			if b, ok := r.Context().Value(backendKey).(*backend.BackendServer); ok {
				b.DecrementConns()
				log.Printf("[DEBUG] Decremented Backend %d (ActiveConns: %d) due to error",
					b.Port, b.GetConns())
			}
			w.WriteHeader(http.StatusBadGateway)
		},

		// Custom connection pooling for performance
		Transport: &http.Transport{
			MaxIdleConns:          100,
			MaxIdleConnsPerHost:   100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 5 * time.Second,
		},
	}

	return proxy
}

func StartProxy(port string, proxy *httputil.ReverseProxy) {

	// Register the proxy as a main HTTP handler
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		log.Printf("Proxying request: %s %s", r.Method, r.URL.Path)
		proxy.ServeHTTP(w, r)
	})

	// start the reverse proxy server
	log.Printf("Least-Connections reverse proxy running on http://localhost%s", port)
	if err := http.ListenAndServe(port, nil); err != nil {
		log.Fatalf("Server error: %v", err)
	}

}
