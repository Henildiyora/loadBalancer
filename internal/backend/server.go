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
}

// NewBackendServer is a constructor helper to build our server configuration
func NewBackendServer(port int) *BackendServer {
	return &BackendServer{
		Port: port,
		Addr: fmt.Sprintf("127.0.0.1:%d", port),
	}
}

func (bs *BackendServer) Start() {
	handler := http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {

			// Simulate a slow response (e.g., 100ms)
			time.Sleep(100 * time.Millisecond)

			// Visually identify which backend answered the request
			fmt.Fprintf(w, "Hello from Backend on port %d\n", bs.Port)
		})

	log.Printf("Starting mock backend server on %s", bs.Addr)

	// Create a custome server instance for finer controal if needed
	server := &http.Server{
		Addr:    bs.Addr,
		Handler: handler,
	}

	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("Failed to start backend on port %d: %v", bs.Port, err)
	}
}

// IncrementConns safely builds up our active request counter
func (bs *BackendServer) IncrementConns() {
	atomic.AddInt64(&bs.ActiveConns, 1)
}

// DecrementConns drops our active request tracker when processing ends
func (bs *BackendServer) DecrementConns() {
	atomic.AddInt64(&bs.ActiveConns, -1)
}

// GetConns reads the current concurent tracking value safely
func (bs *BackendServer) GetConns() int64 {
	return atomic.LoadInt64(&bs.ActiveConns)
}
