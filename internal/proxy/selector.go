// Package proxy — selector.go owns HOW we pick a backend.
//
// Both L4 (TCP) and L7 (HTTP) call Selector.Pick so algorithm behavior stays
// consistent across layers. Switch algorithms with LB_ALGORITHM in main.
package proxy

import (
	"fmt"
	"hash/fnv"
	"math"
	"net"
	"strings"
	"sync"

	"github.com/Henildiyora/loadBalancer/internal/backend"
)

// Algorithm names match the LB_ALGORITHM env values (stable for README / Grafana labels).
type Algorithm string

const (
	LeastConn  Algorithm = "least_conn"  // fewest ActiveConns (default)
	RoundRobin Algorithm = "round_robin" // rotate through healthy backends
	IPHash     Algorithm = "ip_hash"     // sticky: same client IP → same backend
)

// ParseAlgorithm validates a config string.
func ParseAlgorithm(s string) (Algorithm, error) {
	switch Algorithm(strings.TrimSpace(strings.ToLower(s))) {
	case "", LeastConn:
		return LeastConn, nil
	case RoundRobin:
		return RoundRobin, nil
	case IPHash:
		return IPHash, nil
	default:
		return "", fmt.Errorf("unknown algorithm %q (want least_conn|round_robin|ip_hash)", s)
	}
}

// Selector picks a healthy, under-capacity backend using the configured algorithm.
//
// Learning note: production balancers often separate "pool" from "policy".
// Here we keep one struct so you can read all three policies in one file.
type Selector struct {
	targets []*backend.BackendServer
	algo    Algorithm

	mu sync.Mutex

	// least_conn cache: reuse last pick while load is still near the last min.
	lastSelected   *backend.BackendServer
	globalMinConns int64
	cacheThreshold int64

	// round_robin: next index into targets (may land on unhealthy → skip forward).
	rrIndex uint64
}

// NewSelector builds a selector over the given pool.
func NewSelector(targets []*backend.BackendServer, algo Algorithm) *Selector {
	return &Selector{
		targets:        targets,
		algo:           algo,
		globalMinConns: math.MaxInt64,
		cacheThreshold: 2,
	}
}

// Algorithm returns the configured policy name (for /stats and metrics labels).
func (s *Selector) Algorithm() Algorithm {
	return s.algo
}

// Targets returns the backend pool.
func (s *Selector) Targets() []*backend.BackendServer {
	return s.targets
}

// Pick chooses one backend that CanAcceptConnection(), or nil if none can.
//
// clientAddr is used only by ip_hash (host without port is fine). Other
// algorithms ignore it. Pass "" when the client IP is unknown.
func (s *Selector) Pick(clientAddr string) *backend.BackendServer {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch s.algo {
	case RoundRobin:
		return s.pickRoundRobin()
	case IPHash:
		return s.pickIPHash(clientAddr)
	default: // LeastConn
		return s.pickLeastConn()
	}
}

// pickLeastConn: prefer the backend with the fewest in-flight sessions.
// Example: ActiveConns [5, 2, 8] → pick the one with 2.
func (s *Selector) pickLeastConn() *backend.BackendServer {
	// Fast path: cached backend still close to the last known minimum.
	if s.lastSelected != nil && s.lastSelected.CanAcceptConnection() {
		current := s.lastSelected.GetConns()
		if current <= s.globalMinConns+s.cacheThreshold {
			return s.lastSelected
		}
	}

	var chosen *backend.BackendServer
	var minConns int64 = math.MaxInt64

	for _, b := range s.targets {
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
	s.lastSelected = chosen
	s.globalMinConns = minConns
	return chosen
}

// pickRoundRobin: walk the ring, skipping backends that cannot accept.
//
// Why an index instead of "shuffle every time"?
//   Round-robin means each healthy backend gets a roughly equal *count* of
//   new sessions over time — easy to compare against least_conn under load.
func (s *Selector) pickRoundRobin() *backend.BackendServer {
	n := len(s.targets)
	if n == 0 {
		return nil
	}

	start := int(s.rrIndex % uint64(n))
	s.rrIndex++ // advance even if we later return nil (keeps rotation moving)

	for i := 0; i < n; i++ {
		b := s.targets[(start+i)%n]
		if b.CanAcceptConnection() {
			return b
		}
	}
	return nil
}

// pickIPHash: map client IP → backend index for session affinity ("stickiness").
//
// Example: client 1.2.3.4 always hashes to the same slot while that backend
// stays healthy. If it is unhealthy/full, we walk forward to the next eligible
// backend so the request still succeeds (soft stickiness).
func (s *Selector) pickIPHash(clientAddr string) *backend.BackendServer {
	eligible := make([]*backend.BackendServer, 0, len(s.targets))
	for _, b := range s.targets {
		if b.CanAcceptConnection() {
			eligible = append(eligible, b)
		}
	}
	if len(eligible) == 0 {
		return nil
	}

	ip := normalizeClientIP(clientAddr)
	h := fnv.New32a()
	_, _ = h.Write([]byte(ip))
	idx := int(h.Sum32() % uint32(len(eligible)))
	return eligible[idx]
}

// normalizeClientIP strips a port and whitespace.
// "192.0.2.1:54321" → "192.0.2.1",  "2001:db8::1" stays as-is when no port.
func normalizeClientIP(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "unknown"
	}
	// Prefer SplitHostPort — handles host:port and [ipv6]:port.
	host, _, err := net.SplitHostPort(addr)
	if err == nil {
		return host
	}
	return addr
}

// ClientHostFromHTTP returns the client host for L7 ip_hash.
// Prefer X-Forwarded-For (first hop) when present, else RemoteAddr.
func ClientHostFromHTTP(remoteAddr, xForwardedFor string) string {
	if xff := strings.TrimSpace(xForwardedFor); xff != "" {
		// X-Forwarded-For: client, proxy1, proxy2 — use the original client.
		parts := strings.Split(xff, ",")
		return normalizeClientIP(strings.TrimSpace(parts[0]))
	}
	return normalizeClientIP(remoteAddr)
}

// ClientHostFromAddr strips port from a net.Addr string (L4 path).
func ClientHostFromAddr(remote string) string {
	return normalizeClientIP(remote)
}
