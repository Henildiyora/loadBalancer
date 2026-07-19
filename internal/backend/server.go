package backend

import (
	"fmt"
	"log"
	"net/http"
)

func StartHTTPBackend(port int) {
	handler := http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "Hello from Backend on port %d", port)
		})

	addr := fmt.Sprintf(":%d", port)
	log.Printf("Starting mock backend on %s", addr)
	if err := http.ListenAndServe(addr, handler); err != nil {
		log.Fatalf("Failed to start backend: %v", err)
	}
}
