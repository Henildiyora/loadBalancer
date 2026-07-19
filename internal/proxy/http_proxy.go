package main

import (
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
)

func main() {

	// Define the target backend server URL
	targetURL, err := url.Parse("http://localhost:8081")

	if err != nil {
		log.Fatalf("Fail to parse target URL %v", err)
	}

	// Create the reverse proxy using the Rewrite hook
	proxy := &httputil.ReverseProxy{

		Rewrite: func(pr *httputil.ProxyRequest) {

			// Route the request to target backend
			pr.SetURL(targetURL)

			// Update the host handler to match the target backend
			pr.Out.Header.Set("Host", targetURL.Host)

			// Standeread X-forwarded-for hearders for the backend
			// X-Forwarded-For preserves the original client IP
			pr.SetXForwarded()
		},

		// Custom connection pooling for performance
		Transport: &http.Transport{
			MaxIdleConns:        100,
			IdleConnTimeout:     90 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
		},
	}

	// Register the proxy as a main HTTP handler
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		log.Printf("Proxying request: %s %s", r.Method, r.URL.Path)
		proxy.ServeHTTP(w, r)
	})

	// start the reverse proxy server
	log.Println("Reverse proxy running on : 8081...")
	if err := http.ListenAndServe(":8081", nil); err != nil {
		log.Fatalf("Server error: %v", err)
	}

}
