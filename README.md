# Dexus

[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License: BSD 3-Clause](https://img.shields.io/badge/License-BSD--3--Clause-blue.svg)](LICENSE)

**Dexus** is an embeddable Go module runtime, HTTP reverse proxy, and native/Docker process manager for running isolated polyglot services and local apps. It runs either as a standalone gateway (`cmd/dexus`) or in-process inside desktop hosts such as [Multidex](https://github.com/quardexus/multidex).

## Overview

```text
┌──────────────────────────────────────────────┐
│  Host UI / Client (e.g. Multidex)            │
└──────────────────────┬───────────────────────┘
                       │ HTTP
┌──────────────────────▼───────────────────────┐
│  Dexus Runtime & Gateway                     │
│  • Reverse proxy (/v1/{module}/…)            │
│  • Native & Docker module lifecycle manager  │
│  • Plexus: many devices as one               │
└───────┬──────────────┬──────────────┬────────┘
        ▼              ▼              ▼
   Go / Rust       Node / Python   Docker
   Native Bins     Scripts / Web   Containers
```

## Key Features

- **Polyglot Module Runtime**: launches, monitors, and reverse-proxies any HTTP service (Go, Rust, Node.js, Python, PHP, .NET, Java, C/C++ or a Docker container) on isolated loopback ports (`127.0.0.1`).
- **Embeddable Go Packages**: reusable `server`, `dockerclient`, `consolekit`, and `consoleui` packages with zero external runtime daemon required.
- **Offline Docker Container Delivery (`dockerclient`)**: discovers the user's existing Docker daemon, loads digest-checked offline image archives after the embedding host's archive check, enforces loopback ingress, journals ownership before daemon mutations, and preserves named data volumes across upgrades.
- **Plexus, many devices as one (`plexus`)**: contours of devices without a server in the middle. A device looks at and acts on the others, and goes on when the network breaks into parts; when the parts meet again, everyone has the same picture and no order was carried out twice. Off by default.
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

- A module is ready when its port on `127.0.0.1` accepts a connection; its parameters are sent once it answers.
- On Linux and macOS a stop asks the whole process group to end (`SIGTERM`) and kills it two seconds later. Windows has no such request for a program without a window: it ends at once, so a module there should save as it goes. A stop ends everything the module has started, also a browser it opened.
- The lock that keeps a second Dexus away from a module lies beside its folder, or beside `dexus.yml` where Dexus may not write there. `server.module_lease_dir` names a folder of its own.
- Saving `dexus.yml` keeps comments and unknown keys, and unknown keys are named at the start.

```bash
curl http://127.0.0.1:33787/health
curl http://127.0.0.1:33787/v1/info
```

### Use as a Go Dependency

```bash
go get github.com/quardexus/dexus@v0.4.2
```

Key exported packages:

| Package | Purpose |
| --- | --- |
| `github.com/quardexus/dexus/server` | Embeddable HTTP gateway and module manager |
| `github.com/quardexus/dexus/plexus` | Peer-to-peer contours of devices: orders, tasks, shared picture, models and files of other devices |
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
- Secret environment variables are stored separately in owner-only `dexus.secrets.json` and remain write-only through the API. The file is readable text; a program that embeds Dexus can keep them sealed instead (`server.SecretStore`).

## Plexus: Many Devices as One

Turn it on in the configuration; the other devices connect to this address:

```yaml
server:
  plexus_listen: ":8017"
```

```bash
dexus plexus create Home            # on the first device
dexus plexus invite <contour>       # prints a one-time invitation for one device
dexus plexus join plexus1:… Laptop  # on the second device; prints a code
dexus plexus status                 # on the first: compare the code …
dexus plexus admit <request>        # … and let the device in
dexus plexus run <contour> <device id> modules.start '{"name":"example-service"}'
```

- Every device writes only its own signed journal, and devices send each other what the other side misses. Equal records give an equal picture, in whatever order they arrive.
- A thing is changed only by the device it lives on. An order names the last state its author has seen; if something has changed since, nothing is executed and the author gets the news.
- An order for a device that is away waits for it. A repeated order gets the first answer. An action that may or may not have happened is never repeated blindly.
- A task is carried by one device at a time; if that device disappears, another one goes on from the last saved step.

A program that embeds Dexus opens the node with `server.OpenPlexus` and gives it its own tools through the `plexus.Host` interface.

## HTTP API Summary

- `GET /health` — gateway liveness check
- `GET /v1/info` — gateway version and runtime summary
- `GET /v1/modules` — list registered modules and runtime status
- `POST /v1/modules/{name}/start` — start a module
- `POST /v1/modules/{name}/stop` — stop a module
- `PUT /v1/modules/{name}/autostart` — toggle module autostart
- `GET /v1/p2p/status`, `GET /v1/p2p/ws`, `GET /v1/p2p/blobs/{sha256}` — reserved for direct links between nodes: today a node only greets another one and lists who is connected
- `GET /v1/plexus/`, `POST /v1/plexus/…` — contours, devices, orders and tasks while Plexus is on
- `ANY /v1/{module_name}/{path...}` — reverse proxy to the running module (prefix stripped before forwarding; strips the gateway `Authorization` header when `DEXUS_ADMIN_TOKEN` is set so modules authenticate their own APIs independently)
- Module initialization channel: Dexus delivers runtime config over `POST /_dexus/init` with the per-launch `DEXUS_INIT_TOKEN` / `X-Dexus-Init-Token` secret header.

## Security Model

- **Loopback by default & optional admin token**: Dexus binds to `127.0.0.1` by default and rejects cross-origin browser state mutations (`Sec-Fetch-Site` / `Origin`). Binding to a non-loopback address without `DEXUS_ADMIN_TOKEN` logs a startup warning; setting `DEXUS_ADMIN_TOKEN` requires `Authorization: Bearer <token>` on control-plane mutation routes (and control-plane reads when bound beyond loopback). Proxied `/v1/{module_name}/...` traffic is left to each module's own authentication.
- **Container image archives**: Dexus snapshots each archive, checks its SHA-256 against the module contract and hands the snapshot to the embedding host's verifier (`server.SetContainerArchiveVerifier`) before `docker load`. Without a verifier, container modules refuse to start.
- **Module environment**: modules and their consoles inherit the environment of the engine without `DEXUS_ADMIN_TOKEN`; an embedding host names its own secrets with `server.HideEnvironment`.
- **Signed P2P envelopes**: peers authenticate with persistent Ed25519 node keys and signed control envelopes; peer traffic cannot start, stop, or modify local modules.
- **Plexus**: devices speak TLS 1.3 with their own Ed25519 keys and are let in by a one-time invitation and a code compared by a person. Records are encrypted with a key of the contour that changes when a device is removed. Rights are given per device: to order, to carry out, to lend models, to confirm, to read. A device that joins says itself whether the others may act on it. An embedding application names the dangerous actions, which need a confirmation on another device. The device that founded a contour keeps the list of its devices: until it hands that over, nobody else can let a device in or remove one, so a contour whose keeper is lost has to be founded anew.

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
├── plexus/             # Peer-to-peer contours of devices
├── server/             # High-level embeddable Dexus server
├── tests/              # Integration and cross-package test suites
├── dexus-example.yml   # Minimal gateway configuration
├── version.json        # Version of the next release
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

[BSD 3-Clause](LICENSE) © Quardexus

See [Contributing](CONTRIBUTING.md) for the contributor license agreement.
