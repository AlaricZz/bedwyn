# Bedwyn

[Simplified Chinese](README_zh.md)

Bedwyn is a Go gateway that publishes read-only HTTP operations as Model Context Protocol (MCP) tools. An administrator imports an operation from an OpenAPI document, makes a test call, and grants access to specific service identities. Each client connects to the same `/mcp` endpoint and can discover and call the tools granted to its identity.

## Quickstart

The demo requires Go 1.27.4, Python 3.11 or later, and uv. Bedwyn uses the official MCP Go SDK v1.9.0. The repository records dependency versions in `go.mod` and verifies their contents with `go.sum`. On macOS, `brew install go gopls` installs Go and its language server. The project has been tested with gopls v0.24.0. [Go release history](https://go.dev/doc/devel/release) · [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk)

Run these commands from the repository root.

```sh
go version
go test ./...
bash bench/local.sh openapi
```

The script starts a ticket service and the gateway, imports `get_ticket`, calls the upstream API, and grants `reader` access. Look for `reader get_ticket OPS-42`, `observer denied`, and `v4 revocation survived restart`. If Codex CLI is installed, the script also reads ticket `CODEX-42` and checks the upstream instance and request sequence. Each run gets its own directory, ports, and temporary tokens. [Connect your own HTTP API](docs/openapi.md)

## Build and configure

```sh
mkdir -p bin
CGO_ENABLED=0 go build -trimpath -o bin/bedwyn ./cmd/bedwyn
bin/bedwyn -version
```

The `bedwyn` binary serves both the admin API and MCP clients. To run it, configure credentials, a writable catalog directory, and a reachable upstream. Start `bin/bedwyn` after setting the variables below. A new catalog starts empty. Tools become available after an administrator tests and publishes them.

| Setting | Purpose |
|---|---|
| `BEDWYN_ADMIN_TOKEN` | Bearer token for the admin API. |
| `BEDWYN_CLIENTS_<NAME>` | Service bearer token. Configure at least one identity. The suffix is lowercased, so `READER` becomes `reader`. Give each identity and the administrator a distinct token. |
| `BEDWYN_UPSTREAM_URL` | HTTP(S) base URL for new drafts. May include a path prefix. Defaults to `http://127.0.0.1:18081`. |
| `BEDWYN_CATALOG_FILE` | Local JSON file that stores the published catalog. Defaults to `.local/openapi/catalog.json`. |
| `BEDWYN_ADDR` or `-listen` | Listen address. Defaults to `127.0.0.1:8080`. The flag takes precedence. |

MCP clients connect to `http://127.0.0.1:8080/mcp` with their service token. The admin API is under `/admin/openapi`. The catalog stores tool definitions, tested upstream URLs, publication versions, and service names. For external access, the Nginx configuration exposes `/mcp` over TLS and keeps the admin API on loopback. [Deploy behind Nginx](docs/openapi.md#deploy-behind-nginx)

## Development

| Command | What it checks |
|---|---|
| `go test -race ./...` and `go vet ./...` | Data races, concurrent publication, rollback on failure, input validation, cancellation, and static analysis. |
| `bash bench/local.sh smoke` | The Python MCP SDK discovers tools, reads two tickets, and checks invalid arguments and anonymous access. |
| `bash bench/local.sh codex` | The local Codex app-server discovers and calls `get_ticket` and verifies ticket `CODEX-42`. |
| `bash bench/local.sh openapi` | Import, publication, permission transfer, revocation, and recovery after restart. |
| `bash bench/local.sh proxy` | A real Nginx TLS proxy routes an MCP call with a public Host header. Anonymous requests receive 401 and the admin endpoint returns 404. |
| `bash bench/local.sh latency` | Completes a 30-second report call, then uses k6 to measure ticket latency directly and through the gateway. Set `RATE`, `DURATION`, and `VUS` to adjust the load. |

Each script stops the processes it starts and prints the directory under `.local/runs/` containing its logs and measurements. The Codex check explicitly selects the tool without starting a model conversation. Remote MCP upstream discovery, isolation of fast and slow calls, and multi-instance load balancing are planned. [Architecture and v0.1 roadmap](docs/v0.1.md)

Use English for project documentation and user-facing messages. Use the `_zh.md` suffix for Simplified Chinese translations.

## License

[MIT](LICENSE)
