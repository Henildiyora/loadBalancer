package main

import (
	"fmt"
	"net/url"
	"time"

	"github.com/Henildiyora/loadBalancer/internal/backend"
	"github.com/Henildiyora/loadBalancer/internal/proxy"
)

func main() {

	// Define the ports we want out mock servers to use
	ports := []int{8081, 8082, 8083}

	var targets []*url.URL
	for _, port := range ports {

		// initialize the struct configuration
		serverConfig := backend.NewBackendServer(port)

		// The 'go' keyword runs the server in the background so main() keeps executing
		go serverConfig.Start()

		// Construct the destination URL for our proxy array
		targetURL, _ := url.Parse(fmt.Sprintf("http://%s", serverConfig.Addr))
		targets = append(targets, targetURL)

	}

	// Give the mock servers a split second to finish booting up
	time.Sleep(100 * time.Millisecond)

	// Create and start the proxy
	reverseProxy := proxy.NewReverseProxy(targets)
	proxy.StartProxy(":8080", reverseProxy)
}
