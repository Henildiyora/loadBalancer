package main

import (
	"log"
	_ "net/http/pprof"
	"time"

	"github.com/Henildiyora/loadBalancer/internal/backend"
	"github.com/Henildiyora/loadBalancer/internal/proxy"
)

func main() {

	// For normal testing
	// // Define the ports we want out mock servers to use
	// ports := []int{8081, 8082, 8083}
	// targets := make([]*backend.BackendServer, 0, len(ports))

	// For Cached testing
	ports := make([]int, 30) // 30 Backends
	for i := range ports {
		ports[i] = 8081 + i // Ports 8081, 8082, ..., 8110
	}
	targets := make([]*backend.BackendServer, 0, len(ports))

	for _, port := range ports {

		// initialize the struct configuration
		serverConfig := backend.NewBackendServer(port)

		// The 'go' keyword runs the server in the background so main() keeps executing
		go serverConfig.Start()

		// Construct the destination URL for our proxy array
		targets = append(targets, serverConfig)

	}

	// Give backends time to start
	time.Sleep(1 * time.Second) // Increased from 100ms to 1s for reliability

	// Log initial backend status
	for _, b := range targets {
		log.Printf("Backend %d started at %s ", b.Port, b.Addr)
	}

	go func() {
		ticker := time.NewTicker(10 * time.Second) // Check every 10 seconds
		defer ticker.Stop()

		for range ticker.C {
			for _, b := range targets {
				b.CheckHealth()
				log.Printf("Backend %d: Total Reqs = %d, Active Conns = %d, IsHealthy = %t",
					b.Port, b.GetTotalReqs(), b.GetConns(), b.IsHealthy)
			}
		}
	}()

	// Create and start the proxy
	reverseProxy := proxy.NewReverseProxy(targets)
	proxy.StartProxy(":8080", reverseProxy)
}
