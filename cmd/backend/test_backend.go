package main

import (
	"github.com/Henildiyora/loadBalancer/internal/backend"
)

func main() {
	serverConfig := backend.NewBackendServer(8081) // Change port as needed
	serverConfig.Start()
}
