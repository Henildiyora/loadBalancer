package proxy

import (
	"testing"

	"github.com/Henildiyora/loadBalancer/internal/backend"
)

func TestParseAlgorithm(t *testing.T) {
	cases := []struct {
		in      string
		want    Algorithm
		wantErr bool
	}{
		{"", LeastConn, false},
		{"least_conn", LeastConn, false},
		{"ROUND_ROBIN", RoundRobin, false},
		{"ip_hash", IPHash, false},
		{"nope", "", true},
	}
	for _, tc := range cases {
		got, err := ParseAlgorithm(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("ParseAlgorithm(%q): expected error", tc.in)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("ParseAlgorithm(%q)=%q,%v want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestSelector_LeastConn(t *testing.T) {
	b1 := backend.NewBackendServer(1, backend.KindHTTP)
	b2 := backend.NewBackendServer(2, backend.KindHTTP)
	b3 := backend.NewBackendServer(3, backend.KindHTTP)
	b1.IncrementConns()
	b1.IncrementConns()
	b1.IncrementConns()
	b2.IncrementConns()
	b3.IncrementConns()
	b3.IncrementConns()

	sel := NewSelector([]*backend.BackendServer{b1, b2, b3}, LeastConn)
	// Force full scan by setting cache threshold path: empty lastSelected.
	chosen := sel.Pick("")
	if chosen != b2 {
		t.Fatalf("expected :2, got :%d", chosen.Port)
	}
}

func TestSelector_RoundRobin_Cycles(t *testing.T) {
	b1 := backend.NewBackendServer(1, backend.KindHTTP)
	b2 := backend.NewBackendServer(2, backend.KindHTTP)
	b3 := backend.NewBackendServer(3, backend.KindHTTP)
	sel := NewSelector([]*backend.BackendServer{b1, b2, b3}, RoundRobin)

	got := []int{}
	for i := 0; i < 6; i++ {
		c := sel.Pick("")
		if c == nil {
			t.Fatal("unexpected nil")
		}
		got = append(got, c.Port)
	}
	want := []int{1, 2, 3, 1, 2, 3}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("round robin sequence %v want %v", got, want)
		}
	}
}

func TestSelector_RoundRobin_SkipsUnhealthy(t *testing.T) {
	b1 := backend.NewBackendServer(1, backend.KindHTTP)
	b2 := backend.NewBackendServer(2, backend.KindHTTP)
	b3 := backend.NewBackendServer(3, backend.KindHTTP)
	b2.SetHealthy(false)
	sel := NewSelector([]*backend.BackendServer{b1, b2, b3}, RoundRobin)

	for i := 0; i < 4; i++ {
		c := sel.Pick("")
		if c == nil || c.Port == 2 {
			t.Fatalf("picked unhealthy or nil: %#v", c)
		}
	}
}

func TestSelector_IPHash_Stable(t *testing.T) {
	b1 := backend.NewBackendServer(1, backend.KindHTTP)
	b2 := backend.NewBackendServer(2, backend.KindHTTP)
	b3 := backend.NewBackendServer(3, backend.KindHTTP)
	sel := NewSelector([]*backend.BackendServer{b1, b2, b3}, IPHash)

	first := sel.Pick("192.0.2.10:12345")
	for i := 0; i < 10; i++ {
		again := sel.Pick("192.0.2.10:9999") // different port, same host
		if again != first {
			t.Fatalf("ip_hash not sticky: first=%d again=%d", first.Port, again.Port)
		}
	}
}

func TestSelector_IPHash_DifferentClientsMayDiffer(t *testing.T) {
	backends := []*backend.BackendServer{
		backend.NewBackendServer(1, backend.KindHTTP),
		backend.NewBackendServer(2, backend.KindHTTP),
		backend.NewBackendServer(3, backend.KindHTTP),
	}
	sel := NewSelector(backends, IPHash)

	seen := map[int]bool{}
	ips := []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4", "10.0.0.5", "10.0.0.6"}
	for _, ip := range ips {
		c := sel.Pick(ip)
		seen[c.Port] = true
	}
	if len(seen) < 2 {
		t.Fatalf("expected multiple backends across IPs, got %v", seen)
	}
}

func TestSelector_NoneAvailable(t *testing.T) {
	b := backend.NewBackendServer(1, backend.KindHTTP)
	b.SetHealthy(false)
	for _, algo := range []Algorithm{LeastConn, RoundRobin, IPHash} {
		sel := NewSelector([]*backend.BackendServer{b}, algo)
		if sel.Pick("1.2.3.4") != nil {
			t.Fatalf("%s: expected nil", algo)
		}
	}
}

func TestClientHostFromHTTP(t *testing.T) {
	if got := ClientHostFromHTTP("10.0.0.9:80", "203.0.113.1, 10.0.0.1"); got != "203.0.113.1" {
		t.Fatalf("xff: got %q", got)
	}
	if got := ClientHostFromHTTP("10.0.0.9:80", ""); got != "10.0.0.9" {
		t.Fatalf("remote: got %q", got)
	}
}
