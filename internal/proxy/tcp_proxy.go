// Package proxy implements L4 (TCP) and L7 (HTTP) load-balancing proxies.
//
// This file is the L4 path: it accepts raw TCP connections and tunnels bytes
// to the least-loaded healthy backend. Unlike HTTP (L7), we never inspect
// application data — we only forward the byte stream both ways.
package proxy

import (
	"io"
	"log"
	"math"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Henildiyora/loadBalancer/internal/backend"
)

// TCPProxy is a Layer-4 least-connections load balancer.
//
// Learning note: we reuse BackendServer.ActiveConns / IncrementConns so L4 and
// L7 share one counter model. That makes the /stats dashboard easy to read.
type TCPProxy struct {
	targets []*backend.BackendServer

	// Optional cache: reuse lastSelected while its load is still close to the
	// last observed global minimum (within cacheThreshold). Same idea as L7.
	mu             sync.Mutex
	lastSelected   *backend.BackendServer
	globalMinConns int64
	cacheThreshold int64

	// Proxy-level metrics for the stats dashboard (not per-backend).
	TotalSelections atomic.Int64 // times we successfully picked a backend
	DialFailures    atomic.Int64 // backend dial errors
	NoBackendCount  atomic.Int64 // accept closed because nothing was healthy
}

// NewTCPProxy builds an L4 proxy over the given backend pool.
func NewTCPProxy(targets []*backend.BackendServer) *TCPProxy {
	return &TCPProxy{
		targets:        targets,
		globalMinConns: math.MaxInt64,
		cacheThreshold: 2, // reuse cached backend if conns <= min + 2
	}
}

// Targets returns the backend pool (used by the stats server).
func (p *TCPProxy) Targets() []*backend.BackendServer {
	return p.targets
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

	log.Printf("[L4] TCP proxy running on %s", listenAddr)

	for {
		// 1. Accept a new client connection (blocks until someone connects).
		clientConn, err := listener.Accept()
		if err != nil {
			log.Printf("[L4] Failed to accept TCP connection: %v", err)
			continue
		}

		// 2. Pick the least-loaded healthy backend.
		chosen := p.selectBackend()
		if chosen == nil {
			// Example: all backends unhealthy or at MaxConns → close client.
			p.NoBackendCount.Add(1)
			log.Printf("[L4] No healthy backends available; closing client")
			clientConn.Close()
			continue
		}

		// 3. Dial the backend BEFORE counting the connection.
		//    If dial fails we must NOT leave ActiveConns inflated.
		backendConn, err := net.DialTimeout("tcp", chosen.Addr, 3*time.Second)
		if err != nil {
			p.DialFailures.Add(1)
			log.Printf("[L4] Failed to dial backend %s: %v", chosen.Addr, err)
			// Mark unhealthy immediately so the next accept skips it until
			// the health checker confirms it is back.
			chosen.SetHealthy(false)
			clientConn.Close()
			continue
		}

		// 4. Only now register this session on the backend.
		//    IncrementConns also bumps TotalReqs (useful in /stats).
		chosen.IncrementConns()
		p.TotalSelections.Add(1)
		log.Printf("[L4] Route selected -> Port %d (Active Conns: %d)",
			chosen.Port, chosen.GetConns())

		// 5. Bridge client <-> backend on a goroutine so Accept can continue.
		go p.forwardTraffic(clientConn, backendConn, chosen)
	}
}

// selectBackend picks the least-loaded backend that can accept a connection.
//
// Algorithm (least-connections with a small cache):
//  1. If lastSelected is still healthy and its conns <= globalMinConns+threshold,
//     reuse it (avoids scanning every accept under steady load).
//  2. Otherwise full-scan the pool for the true minimum.
//
// Example: backends have ActiveConns [5, 2, 8] → pick the one with 2.
func (p *TCPProxy) selectBackend() *backend.BackendServer {
	p.mu.Lock()
	defer p.mu.Unlock()

	// --- Fast path: reuse cache when still "close enough" to the minimum ---
	if p.lastSelected != nil && p.lastSelected.CanAcceptConnection() {
		current := p.lastSelected.GetConns()
		if current <= p.globalMinConns+p.cacheThreshold {
			return p.lastSelected
		}
	}

	// --- Slow path: full least-connections scan ---
	var chosen *backend.BackendServer
	var minConns int64 = math.MaxInt64

	for _, b := range p.targets {
		// Skip unhealthy or saturated backends.
		if !b.CanAcceptConnection() {
			continue
		}
		current := b.GetConns()
		if current < minConns {
			minConns = current
			chosen = b
		}
	}

	if chosen == nil {
		return nil
	}

	// Refresh cache so the next few accepts can take the fast path.
	p.lastSelected = chosen
	p.globalMinConns = minConns
	return chosen
}

// forwardTraffic copies bytes in BOTH directions until either side closes.
//
// Why WaitGroup?
//   TCP is full-duplex: client→backend and backend→client run at the same time.
//   We must wait for BOTH copies to finish before DecrementConns — otherwise
//   least-connections would think the session ended early.
//
// Why close both conns when either direction ends?
//   Closing unblocks the other io.Copy (it returns on EOF / error). That is a
//   simple learning pattern; production proxies often use CloseWrite for
//   cleaner half-close semantics.
func (p *TCPProxy) forwardTraffic(clientConn, backendConn net.Conn, b *backend.BackendServer) {
	// Always release the least-conn slot when the session is fully done.
	defer b.DecrementConns()
	defer clientConn.Close()
	defer backendConn.Close()

	var wg sync.WaitGroup
	wg.Add(2)

	// Direction A: client → backend
	go func() {
		defer wg.Done()
		if _, err := io.Copy(backendConn, clientConn); err != nil {
			log.Printf("[L4] client->backend copy ended: %v", err)
		}
		// Unblock the other direction if it is still waiting on Read.
		_ = backendConn.Close()
	}()

	// Direction B: backend → client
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
