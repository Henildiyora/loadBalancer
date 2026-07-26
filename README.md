# Load Balancer (Go) — Learning Project

A small **Layer-4 (TCP)** and **Layer-7 (HTTP)** load balancer written in Go to learn how reverse proxies, selection algorithms, health checks, Prometheus metrics, and Grafana dashboards work.

This is **not** Nginx or HAProxy. Everything (mocks + proxies) runs in **one process** so `go run ./cmd` is enough.

## Architecture

```text
                    ┌─────────────────────────┐
   Browser ────────►│  Stats :9090            │
                    │  /  /stats  /metrics    │
                    └───────────┬─────────────┘
                                │ scraped by
                         Prometheus (:9091)
                                │
                            Grafana (:3000)

           ┌────────────────────┼────────────────────┐
           ▼                    ▼                    ▼
    HTTP clients          Health checker         TCP clients
           │                    │                    │
           ▼                    ▼                    ▼
    L7 proxy :8080  ◄──── probes ────►        L4 proxy :9000
           │              Selector                    │
           │     least_conn | round_robin | ip_hash   │
     ┌─────┼─────┐                             ┌─────┼─────┐
     ▼     ▼     ▼                             ▼     ▼     ▼
   :8081 :8082 :8083                         :9001 :9002 :9003
```

| Port | Role |
|------|------|
| `:8080` | L7 HTTP proxy |
| `:8081–8083` | Mock HTTP backends |
| `:9000` | L4 TCP proxy |
| `:9001–9003` | Mock TCP echo backends |
| `:9090` | Dashboard + JSON `/stats` + Prometheus `/metrics` |
| `:9091` | Prometheus UI (Docker) |
| `:3000` | Grafana (Docker) |

## Quick start

```bash
go run ./cmd
```

Change algorithm (applies to **both** L4 and L7):

```bash
LB_ALGORITHM=least_conn  go run ./cmd   # default
LB_ALGORITHM=round_robin go run ./cmd
LB_ALGORITHM=ip_hash     go run ./cmd
```

Then:

```bash
curl http://localhost:8080/
echo "hello" | nc -w 1 localhost 9000
open http://localhost:9090
curl -s http://localhost:9090/metrics | head
```

## Selection algorithms

| Algorithm | Env value | Behavior |
|-----------|-----------|----------|
| Least connections | `least_conn` | Pick healthy backend with fewest `ActiveConns` |
| Round robin | `round_robin` | Rotate through healthy backends in order |
| IP hash | `ip_hash` | Hash client IP → sticky backend (walk forward if unhealthy) |

**How to compare:** run the same load under each algorithm and watch `/stats` totals or Grafana.

```bash
# HTTP burst
for i in $(seq 1 100); do curl -s http://localhost:8080/ >/dev/null & done; wait

# TCP burst
for i in $(seq 1 100); do echo "m-$i" | nc -w 1 127.0.0.1 9000 >/dev/null & done; wait
```

With `round_robin`, totals stay nearly equal. With `least_conn`, slow backends get fewer new requests. With `ip_hash`, one client IP sticks to one backend.

## Health checks

Every ~3s: HTTP `GET /health`, TCP `DialTimeout`. Unhealthy targets are skipped. L4 dial failures mark a backend unhealthy immediately.

## Prometheus + Grafana

### What you are learning

1. The LB **exposes** metrics at `/metrics` (Prometheus text format).
2. **Prometheus scrapes** that URL on an interval (pull model — the LB does not push).
3. **Grafana** queries Prometheus and draws graphs.

### Metrics exposed

| Series | Meaning |
|--------|---------|
| `lb_selections_total` | Successful picks (`layer`, `algorithm`, `backend`) |
| `lb_no_backend_total` | Rejected when pool is empty/full |
| `lb_dial_failures_total` | L4 dial errors |
| `lb_errors_total` | L7 502-style errors |
| `lb_active_connections` | In-flight per backend |
| `lb_backend_up` | `1` healthy / `0` unhealthy |

### Run the stack

Keep the LB running on the host, then:

```bash
docker compose up -d
```

| Service | URL |
|---------|-----|
| Grafana | http://localhost:3000 (login `admin` / `admin`) |
| Prometheus | http://localhost:9091 |
| LB metrics | http://localhost:9090/metrics |

Open Grafana → **Dashboards** → **Load Balancer** (provisioned automatically).

Generate traffic and watch panels update within a few scrape intervals (~5s).

```bash
docker compose down
```

> **Note:** Compose uses `host.docker.internal:9090` so Prometheus can reach the host LB (Docker Desktop Mac/Windows; Linux uses `extra_hosts: host-gateway`).

## Project layout

```text
cmd/main.go
internal/backend/     # mock servers + health probes
internal/proxy/       # L4/L7 proxies + shared Selector
internal/metrics/     # Prometheus series
internal/stats/       # :9090 dashboard, /stats, /metrics
deploy/prometheus/    # scrape config
deploy/grafana/       # datasource + dashboard provisioning
docker-compose.yml
```

## Tests

```bash
go test ./...
```

## Known limitations (by design)

- Single process; mocks and proxies share one binary
- One global `LB_ALGORITHM` for both layers
- In-memory counters; no TLS / auth / config file
- Simple probes (no failure hysteresis)
- Observability stack is local Docker only

## What's next (ideas)

- Weighted round-robin
- Separate algorithms per layer
- Run the LB itself in Compose
- Alertmanager rules on `lb_backend_up`

## License

Use freely for learning and portfolio demos.
