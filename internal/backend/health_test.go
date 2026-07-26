package backend

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCheckHealthTCP_UnreachableMarkedUnhealthy(t *testing.T) {
	// Bind then close so the port is unused.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	b := NewBackendServer(port, KindTCP)
	if !b.Healthy() {
		t.Fatal("expected initial healthy=true")
	}

	b.CheckHealthTCP(200 * time.Millisecond)
	if b.Healthy() {
		t.Fatal("expected unhealthy after failed dial")
	}
}

func TestCheckHealthTCP_ReachableMarkedHealthy(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	port := ln.Addr().(*net.TCPAddr).Port
	b := NewBackendServer(port, KindTCP)
	b.SetHealthy(false)

	b.CheckHealthTCP(500 * time.Millisecond)
	if !b.Healthy() {
		t.Fatal("expected healthy after successful dial")
	}
}

func TestCheckHealthHTTP(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})
	srv := httptest.NewServer(okHandler)
	defer srv.Close()

	// Point backend Addr at the test server host:port.
	b := NewBackendServer(1, KindHTTP)
	b.Addr = srv.Listener.Addr().String()
	b.SetHealthy(false)

	client := srv.Client()
	b.CheckHealthHTTP(client)
	if !b.Healthy() {
		t.Fatal("expected healthy after 200 /health")
	}

	// Now probe a closed server → unhealthy.
	srv.Close()
	b.CheckHealthHTTP(client)
	if b.Healthy() {
		t.Fatal("expected unhealthy after server closed")
	}
}

func TestCanAcceptConnection(t *testing.T) {
	b := NewBackendServer(1, KindHTTP)
	if !b.CanAcceptConnection() {
		t.Fatal("expected can accept initially")
	}

	b.SetHealthy(false)
	if b.CanAcceptConnection() {
		t.Fatal("unhealthy must not accept")
	}

	b.SetHealthy(true)
	b.MaxConns = 1
	b.IncrementConns()
	if b.CanAcceptConnection() {
		t.Fatal("at MaxConns must not accept")
	}
}
