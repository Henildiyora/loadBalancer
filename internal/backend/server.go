package backend

import (
	"fmt"
	"log"
	"net/http"
	"sync/atomic"
	"time"
)

// BackendServer defines the configuration for a single mock backend instance
type BackendServer struct {
	Port        int
	Addr        string
	ActiveConns int64
	IsHealthy   bool
	TotalReqs   int64
	MaxConns    int64
}

// NewBackendServer is a constructor helper to build our server configuration
func NewBackendServer(port int) *BackendServer {
	return &BackendServer{
		Port:      port,
		Addr:      fmt.Sprintf("127.0.0.1:%d", port),
		IsHealthy: true, // Assume healthy initially
		MaxConns:  100,  // Set a reasonable limit
	}
}

func (bs *BackendServer) Start() {

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {

		// Simulate a slow response (e.g., 100ms)
		time.Sleep(100 * time.Millisecond)

		// Visually identify which backend answered the request
		fmt.Fprintf(w, "Hello from Backend on port %d\n", bs.Port)
	})

	// Add /health endpoint
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	})

	log.Printf("Starting mock backend server on %s", bs.Addr)

	// Create a custome server instance for finer controal if needed
	server := &http.Server{
		Addr:    bs.Addr,
		Handler: mux,
	}

	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("Failed to start backend on port %d: %v", bs.Port, err)
	}
}

// CheckHealth pings the backend's /health endpoint and updates IsHealthy
func (bs *BackendServer) CheckHealth() {
	url := fmt.Sprintf("http://%s/health", bs.Addr)
	resp, err := http.Get(url)

	if err != nil || resp.StatusCode != http.StatusOK {
		bs.IsHealthy = false
		log.Printf("Backend %d is UNHEALTHY", bs.Port)
	} else {
		bs.IsHealthy = true
		log.Printf("Backens %d is HEALTHY", bs.Port)
	}
}

// IncrementConns safely builds up our active request counter
func (bs *BackendServer) IncrementConns() {
	atomic.AddInt64(&bs.ActiveConns, 1)

	// Increment connection aslo increment total request
	atomic.AddInt64(&bs.TotalReqs, 1)

}

// DecrementConns drops our active request tracker when processing ends
func (bs *BackendServer) DecrementConns() {
	atomic.AddInt64(&bs.ActiveConns, -1)
}

// GetConns reads the current concurent tracking value safely
func (bs *BackendServer) GetConns() int64 {
	return atomic.LoadInt64(&bs.ActiveConns)
}

// IncrementTotalReqs increment the total request counter
func (bs *BackendServer) IncrementTotalReqs() {
	atomic.AddInt64(&bs.TotalReqs, 1)
}

// GetTotalReqs returns the total number of requests handled
func (bs *BackendServer) GetTotalReqs() int64 {
	return atomic.LoadInt64(&bs.TotalReqs)
}

// CanAcceptConnection check if backend can accept more connections.
func (bs *BackendServer) CanAcceptConnection() bool {
	return bs.IsHealthy && bs.GetConns() < bs.MaxConns
}
