// Package proxy implements L4 (TCP) and L7 (HTTP) load-balancing proxies.
//
// This file is the L4 path: it accepts raw TCP connections and tunnels bytes
// to a backend chosen by the shared Selector. Unlike HTTP (L7), we never
// inspect application data — we only forward the byte stream both ways.
package proxy

import (
	"io"
	"log"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Henildiyora/loadBalancer/internal/backend"
	"github.com/Henildiyora/loadBalancer/internal/metrics"
)

// TCPProxy is a Layer-4 load balancer using the shared Selector.
//
// Learning note: we reuse BackendServer.ActiveConns / IncrementConns so L4 and
// L7 share one counter model. That makes the /stats dashboard easy to read.
type TCPProxy struct {
	selector *Selector

	// Proxy-level metrics for the stats dashboard (not per-backend).
	TotalSelections atomic.Int64 // times we successfully picked a backend
	DialFailures    atomic.Int64 // backend dial errors
	NoBackendCount  atomic.Int64 // accept closed because nothing was healthy
}

// NewTCPProxy builds an L4 proxy over the given backend pool.
func NewTCPProxy(targets []*backend.BackendServer, algo Algorithm) *TCPProxy {
	return &TCPProxy{
		selector: NewSelector(targets, algo),
	}
}

// Algorithm returns the configured selection policy.
func (p *TCPProxy) Algorithm() Algorithm {
	return p.selector.Algorithm()
}

// Targets returns the backend pool (used by the stats server).
func (p *TCPProxy) Targets() []*backend.BackendServer {
	return p.selector.Targets()
}

// Start listens on listenAddr and proxies each accepted connection.
//
// IMPORTANT lifecycle rule (the old bug):
//   NEVER use `defer decrement` inside this Accept loop.
//   defer runs when Start() returns — and Start() is an infinite loop, so
//   counters would only ever go up. Instead we increment after a successful
//   dial and decrement when forwardTraffic finishes.
func (p *TCPProxy) Start(listenAddr string) {
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		log.Fatalf("Failed to start TCP proxy: %v", err)
	}
	defer listener.Close()

	algoLabel := string(p.selector.Algorithm())
	log.Printf("[L4] TCP proxy (%s) running on %s", algoLabel, listenAddr)

	for {
		// 1. Accept a new client connection (blocks until someone connects).
		clientConn, err := listener.Accept()
		if err != nil {
			log.Printf("[L4] Failed to accept TCP connection: %v", err)
			continue
		}

		// 2. Pick a backend (algorithm from Selector; ip_hash uses client IP).
		clientHost := ClientHostFromAddr(clientConn.RemoteAddr().String())
		chosen := p.selector.Pick(clientHost)
		if chosen == nil {
			p.NoBackendCount.Add(1)
			metrics.NoBackendTotal.WithLabelValues("l4", algoLabel).Inc()
			log.Printf("[L4] No healthy backends available; closing client")
			clientConn.Close()
			continue
		}

		// 3. Dial the backend BEFORE counting the connection.
		backendConn, err := net.DialTimeout("tcp", chosen.Addr, 3*time.Second)
		if err != nil {
			p.DialFailures.Add(1)
			metrics.DialFailuresTotal.WithLabelValues("l4").Inc()
			log.Printf("[L4] Failed to dial backend %s: %v", chosen.Addr, err)
			chosen.SetHealthy(false)
			clientConn.Close()
			continue
		}

		// 4. Only now register this session on the backend.
		chosen.IncrementConns()
		p.TotalSelections.Add(1)
		metrics.SelectionsTotal.WithLabelValues("l4", algoLabel, strconv.Itoa(chosen.Port)).Inc()
		log.Printf("[L4] Route selected (%s) -> Port %d (Active Conns: %d)",
			algoLabel, chosen.Port, chosen.GetConns())

		// 5. Bridge client <-> backend on a goroutine so Accept can continue.
		go p.forwardTraffic(clientConn, backendConn, chosen)
	}
}

// forwardTraffic copies bytes in BOTH directions until either side closes.
//
// Why WaitGroup?
//   TCP is full-duplex: client→backend and backend→client run at the same time.
//   We must wait for BOTH copies to finish before DecrementConns.
func (p *TCPProxy) forwardTraffic(clientConn, backendConn net.Conn, b *backend.BackendServer) {
	defer b.DecrementConns()
	defer clientConn.Close()
	defer backendConn.Close()

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		if _, err := io.Copy(backendConn, clientConn); err != nil {
			log.Printf("[L4] client->backend copy ended: %v", err)
		}
		_ = backendConn.Close()
	}()

	go func() {
		defer wg.Done()
		if _, err := io.Copy(clientConn, backendConn); err != nil {
			log.Printf("[L4] backend->client copy ended: %v", err)
		}
		_ = clientConn.Close()
	}()

	wg.Wait()
	log.Printf("[L4] Session closed -> Port %d (Active Conns: %d)",
		b.Port, b.GetConns())
}
