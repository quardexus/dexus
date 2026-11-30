# Dexus

[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Dexus** is an embeddable Go module runtime, HTTP reverse proxy, and native/Docker process manager for running isolated polyglot services and local apps. It runs either as a standalone gateway (`cmd/dexus`) or in-process inside desktop hosts such as [Multidex](https://github.com/quardexus/multidex).

## Overview

```text
┌──────────────────────────────────────────────┐
│  Host UI / Client (e.g. Multidex)            │
└──────────────────────┬───────────────────────┘
                       │ HTTP / SSE / P2P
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
curl http://127.0.0.1:33787/v1/dexus/info
```

### Use as a Go Dependency

```bash
go get github.com/quardexus/dexus@v0.3.14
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
  media-manager:
    args:
      - -config
      - C:\configs\media-manager.json
    env:
      MEDIA_MODE: local
```

- Each `args` item is passed as an exact argv element (no shell interpolation).
- `${PORT}`, `${APP_DIR}`, and `${APP_NAME}` expand at launch; `PORT` is reserved and assigned by Dexus.
- Secret environment variables are stored separately in owner-only `dexus.secrets.json` and remain write-only through the API.

## HTTP API Summary

- `GET /health` — gateway liveness check
- `GET /v1/dexus/info` — gateway version and runtime summary
- `ANY /v1/{module_name}/{path...}` — authenticated reverse proxy to the running module (prefix stripped before forwarding)
- Module initialization channel: Dexus delivers runtime config over `POST /_dexus/init` with the per-launch `DEXUS_INIT_TOKEN` / `X-Dexus-Init-Token` secret header.

## Security Model

- **Loopback by default**: Dexus binds to `127.0.0.1`. Binding to a non-loopback address is rejected unless `DEXUS_ADMIN_TOKEN` is configured, requiring `Authorization: Bearer <token>` on remote admin and mutation routes.
- **Container image archives**: Dexus snapshots each archive, checks its SHA-256 against the module contract and hands the snapshot to the embedding host's verifier (`server.SetContainerArchiveVerifier`) before `docker load`. Without a verifier, container modules refuse to start.
- **No remote kill**: peers cannot stop, disable or change modules that are already installed or running.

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
│   ├── authtoken/      # Constant-time bearer token validation
│   ├── config/         # YAML config, atomic writes, launch profiles, argv/runtime policy
│   ├── consoletext/    # Safe terminal text sanitization
│   ├── modules/        # Native & container process manager, leases, port pool, stop budgets
│   ├── p2p/            # P2P node, blob store, peer routing, TCP/WebSocket transports
│   ├── proxy/          # Module HTTP reverse proxy
│   └── version/        # Build version metadata
├── server/             # High-level embeddable Dexus server
├── tests/              # Integration and cross-package test suites
├── dexus-example.yml   # Minimal gateway configuration
├── version.json        # Release version metadata (0.3.14)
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
