# Dexus

[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Dexus** is an embeddable Go module runtime, HTTP reverse proxy, and native/Docker process manager for running isolated polyglot services and local apps. It runs either as a standalone gateway (`cmd/dexus`) or in-process inside desktop hosts such as [Multidex](https://github.com/quardexus/multidex).

## Overview

```text
┌──────────────────────────────────────────────┐
│  Host UI / Client (e.g. Multidex)            │
└──────────────────────┬───────────────────────┘
                       │ HTTP / P2P
┌──────────────────────▼───────────────────────┐
│  Dexus Runtime & Gateway                     │
│  • Reverse proxy (/v1/{module}/…)            │
│  • Native & Docker module lifecycle manager  │
│  • Signed P2P node mesh & blob store         │
└───────┬──────────────┬──────────────┬────────┘
        ▼              ▼              ▼
   Go / Rust       Node / Python   Docker
   Native Bins     Scripts / Web   Containers
```

## Key Features

- **Polyglot Module Runtime**: launches, monitors, and reverse-proxies any HTTP service (Go, Rust, Node.js, Python, PHP, .NET, Java, C/C++, static web, or Docker container) on isolated loopback ports (`127.0.0.1`).
- **Embeddable Go Packages**: reusable `server`, `dockerclient`, `consolekit`, and `consoleui` packages with zero external runtime daemon required.
- **Offline Docker Container Delivery (`dockerclient`)**: discovers the user's existing Docker daemon, loads digest-checked offline image archives after the embedding host's archive check, enforces loopback ingress, journals ownership before daemon mutations, and preserves named data volumes across upgrades.
- **Signed P2P Mesh**: every node signs its envelopes with a persistent Ed25519 node key whose fingerprint is its node ID, so one peer cannot speak for another.
- **Interactive Terminal Console**: built-in pseudographic TUI (`consoleui`) with opt-in handoff for modules declaring `console.mode: native`.

## Quick Start

### Install & Build

Requires **Go 1.25+**.

```bash
git clone https://github.com/quardexus/dexus.git
cd dexus

go mod download
go test ./...
go build ./cmd/dexus
```

Or using `Makefile`:

```bash
make test
make build
make run
```

By default, the gateway listens on `http://127.0.0.1:33787` (see [`dexus-example.yml`](dexus-example.yml)). Use `--no-tui` when running non-interactively.

```bash
curl http://127.0.0.1:33787/health
curl http://127.0.0.1:33787/v1/info
```

### Use as a Go Dependency

```bash
go get github.com/quardexus/dexus@v0.3.15
```

Key exported packages:

| Package | Purpose |
| --- | --- |
| `github.com/quardexus/dexus/server` | Embeddable HTTP gateway and module manager |
| `github.com/quardexus/dexus/dockerclient` | Local Docker CLI/daemon discovery, offline image loading, and container lifecycle |
| `github.com/quardexus/dexus/consolekit` | Shared terminal-handoff contract for native module TUIs |
| `github.com/quardexus/dexus/consoleui` | Cross-platform Bubble Tea pseudographic module management console |

Agent CLI discovery and session control live in the separate [`github.com/quardexus/agentkit`](https://github.com/quardexus/agentkit) module.

## Configuration & Launch Profiles

Minimal [`dexus-example.yml`](dexus-example.yml):

```yaml
server:
  port: 33787
  internal_port_range:
    start: 34000
    end: 34999
modules: []
```

Per-app launch profiles are namespaced by installed alias so upgrades never overwrite user configuration:

```yaml
launch_profiles:
  example-service:
    args:
      - -config
      - /etc/example-service/config.json
    env:
      SERVICE_MODE: local
```

- Each `args` item is passed as an exact argv element (no shell interpolation).
- `${PORT}`, `${APP_DIR}`, and `${APP_NAME}` expand at launch; `PORT` is reserved and assigned by Dexus.
- Secret environment variables are stored separately in owner-only `dexus.secrets.json` and remain write-only through the API.

## HTTP API Summary

- `GET /health` — gateway liveness check
- `GET /v1/info` — gateway version and runtime summary
- `GET /v1/modules` — list registered modules and runtime status
- `POST /v1/modules/{name}/start` — start a module
- `POST /v1/modules/{name}/stop` — stop a module
- `PUT /v1/modules/{name}/autostart` — toggle module autostart
- `GET /v1/p2p/status`, `GET /v1/p2p/ws`, `GET /v1/p2p/blobs/{sha256}` — P2P node status, WebSocket transport, and content-addressed blob fetch
- `ANY /v1/{module_name}/{path...}` — reverse proxy to the running module (prefix stripped before forwarding; strips the gateway `Authorization` header when `DEXUS_ADMIN_TOKEN` is set so modules authenticate their own APIs independently)
- Module initialization channel: Dexus delivers runtime config over `POST /_dexus/init` with the per-launch `DEXUS_INIT_TOKEN` / `X-Dexus-Init-Token` secret header.

## Security Model

- **Loopback by default & optional admin token**: Dexus binds to `127.0.0.1` by default and rejects cross-origin browser state mutations (`Sec-Fetch-Site` / `Origin`). Binding to a non-loopback address without `DEXUS_ADMIN_TOKEN` logs a startup warning; setting `DEXUS_ADMIN_TOKEN` requires `Authorization: Bearer <token>` on control-plane mutation routes (and control-plane reads when bound beyond loopback). Proxied `/v1/{module_name}/...` traffic is left to each module's own authentication.
- **Container image archives**: Dexus snapshots each archive, checks its SHA-256 against the module contract and hands the snapshot to the embedding host's verifier (`server.SetContainerArchiveVerifier`) before `docker load`. Without a verifier, container modules refuse to start.
- **Module environment**: modules and their consoles inherit the environment of the engine without `DEXUS_ADMIN_TOKEN`; an embedding host names its own secrets with `server.HideEnvironment`.
- **Signed P2P envelopes**: peers authenticate with persistent Ed25519 node keys and signed control envelopes; peer traffic cannot start, stop, or modify local modules.

## Repository Layout

```text
.
├── cmd/
│   └── dexus/          # Standalone Dexus gateway & TUI binary
├── consolekit/         # Module native-console handoff contract
├── consoleui/          # Pseudographic TUI (Bubble Tea)
├── dockerclient/       # Docker daemon discovery, offline images, container runtime
├── internal/
│   ├── api/            # HTTP control plane, admin auth, browser CSRF gate
│   ├── authtoken/      # Random bearer tokens and their check
│   ├── config/         # YAML config, atomic writes, launch profiles, argv/runtime policy
│   ├── consoleout/     # Engine output that never waits for a blocked console
│   ├── consoletext/    # Safe terminal text sanitization
│   ├── modules/        # Native & container process manager, leases, port pool, stop budgets
│   ├── p2p/            # P2P node, blob store, peer routing, TCP/WebSocket transports
│   ├── proxy/          # Module HTTP reverse proxy
│   ├── version/        # Build version metadata
│   └── winjob/         # Process trees on Windows
├── server/             # High-level embeddable Dexus server
├── tests/              # Integration and cross-package test suites
├── dexus-example.yml   # Minimal gateway configuration
├── version.json        # Release version metadata (0.3.15)
└── Makefile            # Build, format, vet, and test targets
```

## Documentation

- [Docker Runtime & Isolation Boundaries](dockerclient/README.md)
- [Example Configuration](dexus-example.yml)

## Development & Testing

```bash
make fmt            # Format Go sources
make vet            # Run go vet ./...
make test           # Run all unit & integration tests
make test-race      # Run full test suite with -race
make build-all      # Cross-compile standalone binaries
```

## License

[MIT](LICENSE) © Quardexus
