# Publish an OpenAPI operation as an MCP tool

[Simplified Chinese](openapi_zh.md)

This walkthrough publishes `GET /tickets/{id}` as the `get_ticket` tool and grants one service identity access. To run the whole example automatically, run `bash bench/local.sh openapi` from the repository root. It starts a ticket service, Bedwyn, and two MCP clients with different identities, using a fresh directory and temporary tokens.

## Start the upstream and gateway

In the first terminal, build the gateway and the example ticket service from the repository root. When connecting an existing API, use that service's address as the upstream URL.

```sh
mkdir -p bin
CGO_ENABLED=0 go build -trimpath -o bin/bedwyn ./cmd/bedwyn
go build -trimpath -o bin/fixture ./bench/fixture
bin/fixture -listen 127.0.0.1:18081
```

In a second terminal, start in the same directory and generate separate tokens for the administrator, `reader`, and `observer`. Wait for the gateway to print its listening address before importing the tool.

```sh
token() { python3 -c 'import secrets; print(secrets.token_urlsafe(32))'; }
export BEDWYN_ADMIN_TOKEN="$(token)"
export BEDWYN_CLIENTS_READER="$(token)"
export BEDWYN_CLIENTS_OBSERVER="$(token)"
export BEDWYN_UPSTREAM_URL=http://127.0.0.1:18081
bin/bedwyn -listen 127.0.0.1:8080 &
gateway_pid=$!
```

## Import, test, and publish

Upload the OpenAPI file and select `get_ticket` by its `operationId`. The returned draft contains the tool name, the upstream path, and an MCP input schema derived from the operation's parameters. On a fresh gateway both clients still have empty tool lists at this point. [Example OpenAPI document](../examples/tickets.openapi.yaml)

```sh
admin_url=http://127.0.0.1:8080/admin/openapi
admin() { curl --noproxy 127.0.0.1 --fail-with-body -sS -H "Authorization: Bearer $BEDWYN_ADMIN_TOKEN" "$@"; }
draft_id=$(admin -H 'Content-Type: application/yaml' \
  --data-binary @examples/tickets.openapi.yaml "$admin_url/import?operationId=get_ticket" |
  python3 -c 'import json, sys; print(json.load(sys.stdin)["id"])')
```

The test call sends `GET /tickets/OPS-TRY` to the upstream. Its response includes `id`, `kind`, `provider`, and an increasing `sequence` number. A successful test makes the draft eligible for publication. The `subjects` array is the complete list of identities authorized to use the tool.

```sh
admin -H 'Content-Type: application/json' --data '{"id":"OPS-TRY"}' \
  "$admin_url/drafts/$draft_id/try"
admin -H 'Content-Type: application/json' --data '{"subjects":["reader"]}' \
  "$admin_url/drafts/$draft_id/publish"
admin "$admin_url/publication"
```

The `reader` identity can now discover and call `get_ticket`. The tool is absent from the `observer` catalog, and a direct call by that identity returns an MCP error. If Codex CLI is installed, use its MCP client to read ticket `CODEX-42` from upstream instance `fixture-a`.

```sh
BEDWYN_TOKEN="$BEDWYN_CLIENTS_READER" BEDWYN_URL=http://127.0.0.1:8080/mcp \
  python3 bench/codex_smoke.py
```

To register the endpoint in your own Codex CLI, set `BEDWYN_TOKEN` in the client shell to that service's token and run the command below. Codex stores the URL and the environment variable name. In a new session, ask it to use `get_ticket` to look up `OPS-42`. Check the ticket ID, provider, and sequence in the result.

```sh
codex mcp add bedwyn --url http://127.0.0.1:8080/mcp --bearer-token-env-var BEDWYN_TOKEN
```

To change the grants, import and test the operation again, then publish it with the new `subjects` list. To revoke the tool, run the command below. Existing clients see the permission change on their next list or call. When finished, run `kill "$gateway_pid"` in the second terminal and press Ctrl+C in the first to stop the ticket service.

```sh
admin -X DELETE "$admin_url/tools/get_ticket"
```

## Deploy behind Nginx

Run Bedwyn on `127.0.0.1:8080` on the Nginx host. Copy the MCP routing configuration to `/etc/nginx/bedwyn-mcp.conf`. Add the following to the Nginx `http` block, substituting your public hostname and certificate paths. [MCP routing configuration](../deploy/nginx/mcp.conf)

```nginx
upstream bedwyn_backend {
    server 127.0.0.1:8080;
}

server {
    listen 443 ssl;
    server_name mcp.example.com;
    ssl_certificate /path/to/fullchain.pem;
    ssl_certificate_key /path/to/privkey.pem;

    include /etc/nginx/bedwyn-mcp.conf;
}
```

Run `nginx -t`, then reload Nginx. MCP clients connect to `https://mcp.example.com/mcp` with their service tokens. The proxy sets the upstream `Host` header to a loopback address to satisfy the MCP SDK's default host check. Administrators use Bedwyn's loopback address to manage tools.

Run `bash bench/local.sh proxy` on a machine with Nginx, OpenSSL, Go, Python 3.11 or later, and uv to exercise the proxy with a temporary TLS certificate.

## Supported operations and catalog state

- Import one GET operation by `operationId` from a single OpenAPI 3.0.x or 3.1.x YAML or JSON document. It must allow unauthenticated upstream access and declare a successful `application/json` response. References may point within the same document. Required string parameters can each occupy a whole path segment and can specify an enum, pattern, or length limits. Query parameters, request bodies, and operations requiring upstream credentials are unsupported.
- The gateway uses the administrator's upstream base URL for the test call and records that URL with the published tool and its grants. Changing the default upstream affects new drafts. A client needs only its own service token.
- The published catalog defaults to `.local/openapi/catalog.json`. Override it with `BEDWYN_CATALOG_FILE`. One running gateway holds the file lock. On restart it restores published tools and grants. If an import, test call, or publication fails, clients continue using the last published version.
- Drafts expire 30 minutes after import. When a publication or revocation changes the version, Bedwyn releases the old tool definitions and briefly retains draft IDs so clients can receive HTTP 409. The gateway keeps up to 128 draft records and evicts old-version records first. If all slots hold current drafts, importing a new tool returns HTTP 429. Reimporting the same tool can replace its current draft.

## Troubleshooting

| Symptom | What to check |
|---|---|
| HTTP 401 or 403 | A missing or unknown token returns 401. A service token on an admin URL or an admin token on `/mcp` returns 403. Check the endpoint and token together. |
| Publication returns 409 | The latest test of the draft must succeed. If another publication or revocation changed the version, import and test the operation again. |
| Draft lookup returns 404 or import returns 429 | Reimport a missing or expired draft. At the draft limit, publish a current draft or wait for one to expire before importing a new tool. |
| Test call returns 502 or 504 | For 502, check the upstream path, response status, JSON content type, and 64 KiB response limit. A 504 indicates that the upstream exceeded the 40-second deadline. |
| A client cannot find its tool | Read `/admin/openapi/publication` with the admin token. Check the version, tool name, and `subjects`, then list tools again with the client's token. |
| The gateway cannot lock the catalog at startup | Check that the previous process has exited and that the directory is writable. The lock is released when the process exits. |
