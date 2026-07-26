# Load Balancer (Go) — Learning Project

A small **Layer-4 (TCP)** and **Layer-7 (HTTP)** load balancer written in Go to learn how reverse proxies, least-connections routing, health checks, and connection accounting work.

This is **not** Nginx or HAProxy. Everything runs in **one process** with mock backends so you can experiment with `go run`.

## Architecture

```text
                    ┌─────────────────────────┐
   Browser ────────►│  Stats dashboard :9090  │
                    │  GET /  and  GET /stats │
                    └───────────┬─────────────┘
                                │ reads counters
           ┌────────────────────┼────────────────────┐
           ▼                    ▼                    ▼
    HTTP clients          Health checker         TCP clients
           │                    │                    │
           ▼                    ▼                    ▼
    L7 proxy :8080  ◄──── probes ────►        L4 proxy :9000
           │                                         │
     ┌─────┼─────┐                             ┌─────┼─────┐
     ▼     ▼     ▼                             ▼     ▼     ▼
   :8081 :8082 :8083                         :9001 :9002 :9003
   (HTTP mocks)                               (TCP echo mocks)
```

| Port | Role |
|------|------|
| `:8080` | L7 HTTP least-connections proxy |
| `:8081–8083` | Mock HTTP backends (`/` + `/health`) |
| `:9000` | L4 TCP least-connections proxy |
| `:9001–9003` | Mock TCP echo backends |
| `:9090` | Live dashboard + JSON `/stats` |

## Quick start

```bash
go run ./cmd
```

Then:

```bash
# L7 — you should see different backend ports across requests
curl http://localhost:8080/

# L4 — echo through the TCP proxy
echo "hello" | nc localhost 9000

# Metrics
curl -s http://localhost:9090/stats | head
open http://localhost:9090   # dashboard
```

## How least-connections works

Both proxies track **ActiveConns** per backend:

1. On accept / request → pick the healthy backend with the **fewest** in-flight sessions (with a small cache so we do not always full-scan).
2. **Increment** when the session starts (after a successful dial on L4).
3. **Decrement** when the session ends (HTTP response finished, or both TCP copy directions done).

Slow HTTP backends hold `ActiveConns` longer (they sleep on purpose), so new traffic naturally prefers lighter nodes — easy to see on the dashboard under load.

## Health checks

Every ~3 seconds:

- **HTTP backends** → `GET /health`
- **TCP backends** → short `DialTimeout`

Unhealthy targets are skipped. An L4 dial failure also marks that backend unhealthy immediately.

## How to verify (good README demo)

1. Start the app, open [http://localhost:9090](http://localhost:9090).
2. Run a burst of HTTP traffic and watch `activeConns` / `totalReqs` move:

   ```bash
   for i in $(seq 1 30); do curl -s http://localhost:8080/ >/dev/null & done; wait
   ```

3. TCP spread:

   ```bash
   for i in $(seq 1 20); do echo "ping-$i" | nc -w 1 localhost 9000 & done; wait
   curl -s http://localhost:9090/stats
   ```

4. Failure behavior: stop accepting on a backend (or block the port) and watch it flip to **unhealthy**; with all backends down, L7 returns **503**.

## Load-test hints

If you have [`hey`](https://github.com/rakyll/hey):

```bash
hey -n 500 -c 20 http://localhost:8080/
```

What “good” looks like for this demo:

- Requests distribute across `:8081–8083` (check response bodies or `/stats` `totalReqs`).
- `activeConns` rises under concurrency and returns toward `0` when idle.
- Dashboard updates about once per second without crashing the proxy.

## Project layout

```text
cmd/main.go                 # wires backends, proxies, health, stats
internal/backend/           # mock HTTP + TCP servers, health probes
internal/proxy/http_proxy.go # L7 least-connections reverse proxy
internal/proxy/tcp_proxy.go  # L4 TCP tunnel proxy
internal/stats/             # :9090 dashboard + JSON API
```

## Tests

```bash
go test ./...
```

Covers least-connections selection, L7 503 when no backends, L4 echo + connection accounting, health probes, and `/stats` JSON shape.

## Known limitations (by design)

- Single process; mocks and proxies share one binary
- In-memory counters only (no persistence)
- No TLS termination, auth, or config file
- Simple active probes (no failure thresholds / hysteresis)
- Educational comments and demos over production hardening

## What's next (ideas)

- Round-robin vs least-connections comparison flag
- Prometheus `/metrics` export
- Config file / CLI flags for ports and intervals
- Half-close (`CloseWrite`) polish on the TCP path

## License

Use freely for learning and portfolio demos.
