#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
mode=${1:-smoke}
if [[ "$mode" != smoke && "$mode" != latency && "$mode" != codex && "$mode" != openapi && "$mode" != proxy ]]; then
  echo "Usage: bash bench/local.sh [smoke|latency|codex|openapi|proxy]" >&2
  exit 2
fi
command -v go >/dev/null || { echo "Install the Go toolchain specified by go.mod" >&2; exit 1; }
if [[ "$mode" == codex ]]; then
  command -v codex >/dev/null || { echo "Install Codex CLI to run its MCP client" >&2; exit 1; }
else
  command -v uv >/dev/null || { echo "Install uv to run the independent MCP client" >&2; exit 1; }
fi
if [[ "$mode" == latency ]]; then
  command -v k6 >/dev/null || { echo "Install k6 to run the open-loop benchmark" >&2; exit 1; }
fi
if [[ "$mode" == proxy ]]; then
  command -v nginx >/dev/null || { echo "Install Nginx to test the TLS proxy" >&2; exit 1; }
  command -v openssl >/dev/null || { echo "Install OpenSSL to generate a test certificate" >&2; exit 1; }
fi
mkdir -p .local/runs
run_dir=$(mktemp -d "$PWD/.local/runs/run.XXXXXX")
echo "Run directory: $run_dir"
mkdir -p bin
CGO_ENABLED=0 go build -trimpath -o bin/bedwyn ./cmd/bedwyn
CGO_ENABLED=0 go build -trimpath -o bin/fixture ./bench/fixture
new_token() { python3 -c 'import secrets; print(secrets.token_urlsafe(32))'; }
export BEDWYN_TOKEN
BEDWYN_TOKEN=$(new_token)

fixture_pid=''
gateway_pid=''
proxy_pid=''
cleanup() {
  for pid in "$proxy_pid" "$gateway_pid" "$fixture_pid"; do
    if [[ -n "$pid" ]]; then kill "$pid" 2>/dev/null || true; fi
  done
  wait 2>/dev/null || true
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

wait_for_port() {
  local pid=$1 logfile=$2 pattern=$3 port
  for ((attempt=0; attempt<300; attempt++)); do
    port=$(sed -nE "$pattern" "$logfile" | tail -1)
    if [[ -n "$port" ]]; then echo "$port"; return 0; fi
    if ! kill -0 "$pid" 2>/dev/null; then break; fi
    sleep 0.2
  done
  tail -40 "$logfile" >&2
  return 1
}

bin/fixture -listen 127.0.0.1:0 >"$run_dir/fixture.log" 2>&1 &
fixture_pid=$!
fixture_port=$(wait_for_port "$fixture_pid" "$run_dir/fixture.log" 's|.*listening on http://127.0.0.1:([0-9]+).*|\1|p')
export BEDWYN_UPSTREAM_URL="http://127.0.0.1:$fixture_port"
start_gateway() {
  local log=$1 port
  bin/bedwyn -listen 127.0.0.1:0 >"$log" 2>&1 &
  gateway_pid=$!
  port=$(wait_for_port "$gateway_pid" "$log" 's|.*listening on http://127.0.0.1:([0-9]+).*|\1|p')
  export BEDWYN_URL="http://127.0.0.1:$port/mcp"
}

export BEDWYN_ADMIN_TOKEN BEDWYN_CLIENTS_OBSERVER
BEDWYN_ADMIN_TOKEN=$(new_token)
BEDWYN_CLIENTS_OBSERVER=$(new_token)
export BEDWYN_CLIENTS_READER="$BEDWYN_TOKEN" BEDWYN_CATALOG_FILE="$run_dir/catalog.json"
if [[ "$mode" == openapi ]]; then
  for phase in publish restore revoked; do
    if [[ "$phase" == revoked ]]; then
      # A change to the default for new drafts must not redirect a published tool.
      export BEDWYN_UPSTREAM_URL="http://127.0.0.1:$fixture_port/changed-default"
    fi
    start_gateway "$run_dir/gateway-$phase.log"
    uv run --script bench/openapi_smoke.py "$phase" | tee "$run_dir/$phase.log"
    if [[ "$phase" == publish ]] && command -v codex >/dev/null; then
      python3 bench/codex_smoke.py | tee "$run_dir/codex.log"
    fi
    kill "$gateway_pid"
    wait "$gateway_pid" || true
    gateway_pid=''
  done
  exit 0
fi

start_gateway "$run_dir/gateway.log"
publish_read_tool() {
  local name=$1 draft base=${BEDWYN_URL%/mcp}/admin/openapi
  draft=$(admin -H 'Content-Type: application/yaml' --data-binary @examples/tickets.openapi.yaml \
    "$base/import?operationId=$name" | python3 -c 'import json, sys; print(json.load(sys.stdin)["id"])')
  admin -H 'Content-Type: application/json' -d '{"id":"PREVIEW"}' "$base/drafts/$draft/try" >/dev/null
  admin -H 'Content-Type: application/json' -d '{"subjects":["reader"]}' "$base/drafts/$draft/publish" >/dev/null
}
admin() { curl --noproxy '*' --fail-with-body -sS --max-time 45 -H "Authorization: Bearer $BEDWYN_ADMIN_TOKEN" "$@"; }
publish_read_tool get_ticket

test_proxy() {
  local gateway_port proxy_port attempt ready
  gateway_port=${BEDWYN_URL#http://127.0.0.1:}
  gateway_port=${gateway_port%/mcp}
  proxy_port=$(python3 - <<'PY'
import socket

with socket.socket() as listener:
    listener.bind(("127.0.0.1", 0))
    print(listener.getsockname()[1])
PY
)
  openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=localhost \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$run_dir/tls.key" \
    -out "$run_dir/tls.crt" >"$run_dir/openssl.log" 2>&1 || { cat "$run_dir/openssl.log" >&2; return 1; }
  cat >"$run_dir/nginx.conf" <<NGINX
pid "$run_dir/nginx.pid";
error_log stderr;
events {}
http {
    access_log off;
    client_body_temp_path "$run_dir/client-body";
    proxy_temp_path "$run_dir/proxy";
    fastcgi_temp_path "$run_dir/fastcgi";
    uwsgi_temp_path "$run_dir/uwsgi";
    scgi_temp_path "$run_dir/scgi";
    upstream bedwyn_backend { server 127.0.0.1:$gateway_port; }
    server {
        listen 127.0.0.1:$proxy_port ssl;
        server_name bedwyn.example.test;
        ssl_certificate "$run_dir/tls.crt";
        ssl_certificate_key "$run_dir/tls.key";
        include "$PWD/deploy/nginx/mcp.conf";
    }
}
NGINX
  nginx -t -e stderr -p "$run_dir" -c "$run_dir/nginx.conf"
  nginx -e stderr -p "$run_dir" -c "$run_dir/nginx.conf" -g 'daemon off;' >"$run_dir/nginx.log" 2>&1 &
  proxy_pid=$!
  export BEDWYN_URL="https://127.0.0.1:$proxy_port/mcp"
  for ((attempt=0; attempt<50; attempt++)); do
    if ready=$(curl --noproxy '*' --cacert "$run_dir/tls.crt" --max-time 1 -s -o /dev/null -w '%{http_code}' "$BEDWYN_URL") && [[ "$ready" == 401 ]]; then
      uv run --script bench/smoke.py --proxy-cert "$run_dir/tls.crt" | tee "$run_dir/proxy-smoke.log"
      return
    fi
    if ! kill -0 "$proxy_pid" 2>/dev/null; then break; fi
    sleep 0.2
  done
  tail -40 "$run_dir/nginx.log" >&2
  return 1
}

if [[ "$mode" == codex ]]; then
  python3 bench/codex_smoke.py | tee "$run_dir/codex.log"
elif [[ "$mode" == smoke ]]; then
  uv run --script bench/smoke.py | tee "$run_dir/smoke.log"
elif [[ "$mode" == proxy ]]; then
  test_proxy
else
  publish_read_tool get_report
  uv run --script bench/smoke.py --slow | tee "$run_dir/smoke.log"
  for route in direct gateway; do
    ROUTE="$route" k6 run --quiet --no-usage-report --summary-export "$run_dir/$route-summary.json" \
      --out "json=$run_dir/$route-samples.ndjson" bench/latency.js | tee "$run_dir/$route-k6.log"
  done
  python3 bench/histogram.py "$run_dir"
fi
