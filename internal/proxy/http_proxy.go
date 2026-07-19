package proxy

import (
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"time"
)

func NewReverseProxy(targets []*url.URL) *httputil.ReverseProxy {

	// Counter for round-robin rotation
	var counter uint64

	// Create the reverse proxy using the Rewrite hook
	proxy := &httputil.ReverseProxy{

		Rewrite: func(pr *httputil.ProxyRequest) {

			// Automatic increment the counter and modulo by total backends
			idx := atomic.AddUint64(&counter, 1) % uint64(len(targets))
			targetURL := targets[idx]

			// Route the request to target backend
			pr.SetURL(targetURL)

			// Update the host handler to match the target backend
			pr.Out.Header.Set("Host", targetURL.Host)

			// Standeread X-forwarded-for hearders for the backend
			// X-Forwarded-For preserves the original client IP
			pr.SetXForwarded()

			log.Printf("[Proxy Log] Forwarded traffic to target index %d -> %s", idx, targetURL.String())
		},

		// Custom connection pooling for performance
		Transport: &http.Transport{
			MaxIdleConns:        100,
			IdleConnTimeout:     90 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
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
	log.Printf("Reverse proxy running on http://localhost%s ", port)

	if err := http.ListenAndServe(port, nil); err != nil {
		log.Fatalf("Server error: %v", err)
	}

}
