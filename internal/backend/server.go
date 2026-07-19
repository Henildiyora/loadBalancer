package backend

import (
	"fmt"
	"log"
	"net/http"
)

// BackendServer defines the configuration for a single mock backend instance
type BackendServer struct {
	Port int
	Addr string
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

			// Visually identify which backend answered the request
			fmt.Fprintf(w, "Hello from Backend on port %d\n", bs.Port)
		})

	log.Printf("Starting mock backend server on %s", bs.Addr)

	// Create a custome server instance for finer controal if needed
	server := &http.Server{
		Addr:    bs.Addr,
		Handler: handler,
	}

	if err := server.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatalf("Failed to start backend on port %d: %v", bs.Port, err)
	}
}
