# 从 OpenAPI 文件发布工单工具

[English](openapi.md)

在仓库根目录运行 `bash bench/local.sh openapi` 即可完成自动验收。脚本启动独立的工单上游、网关和两个身份不同的 MCP 客户端。每轮使用新目录和临时令牌。下面的命令可在本机逐步操作同一条链路。

## 启动上游与网关

在仓库根目录打开第一个终端，编译网关和工单上游。实际接入已有 HTTP API 时，使用该服务自己的地址即可。

```sh
mkdir -p bin
CGO_ENABLED=0 go build -trimpath -o bin/bedwyn ./cmd/bedwyn
go build -trimpath -o bin/fixture ./bench/fixture
bin/fixture -listen 127.0.0.1:18081
```

在同一目录打开第二个终端，为管理员、`reader` 和 `observer` 分别生成令牌。等网关打印监听地址后，再执行导入。

```sh
token() { python3 -c 'import secrets; print(secrets.token_urlsafe(32))'; }
export BEDWYN_ADMIN_TOKEN="$(token)"
export BEDWYN_CLIENTS_READER="$(token)"
export BEDWYN_CLIENTS_OBSERVER="$(token)"
export BEDWYN_UPSTREAM_URL=http://127.0.0.1:18081
bin/bedwyn -listen 127.0.0.1:8080 &
gateway_pid=$!
```

## 导入、试调用和发布

管理员上传原始文件，并通过 `operationId` 选择其中的 `get_ticket`。返回的草稿包含工具名、上游路径和根据文件参数生成的 MCP 输入 schema。此时两个服务身份的工具列表都为空（首次启动时）。[示例 OpenAPI 文件](../examples/tickets.openapi.yaml)

```sh
admin_url=http://127.0.0.1:8080/admin/openapi
admin() { curl --noproxy 127.0.0.1 --fail-with-body -sS -H "Authorization: Bearer $BEDWYN_ADMIN_TOKEN" "$@"; }
draft_id=$(admin -H 'Content-Type: application/yaml' \
  --data-binary @examples/tickets.openapi.yaml "$admin_url/import?operationId=get_ticket" |
  python3 -c 'import json, sys; print(json.load(sys.stdin)["id"])')
```

试调用会实际执行 `GET /tickets/OPS-TRY`。上游回包包含 `id`、`kind`、`provider` 和逐次递增的 `sequence`。只有试调用成功的草稿才能发布。发布请求中的 `subjects` 是这项工具的完整授权名单。

```sh
admin -H 'Content-Type: application/json' --data '{"id":"OPS-TRY"}' \
  "$admin_url/drafts/$draft_id/try"
admin -H 'Content-Type: application/json' --data '{"subjects":["reader"]}' \
  "$admin_url/drafts/$draft_id/publish"
admin "$admin_url/publication"
```

现在 `reader` 可以发现和调用 `get_ticket`。`observer` 的目录里看不到它，直接点名调用也会收到 MCP 错误。本机有 Codex 时，可用其 MCP 客户端读一张工单，预期返回 `CODEX-42` 和上游实例 `fixture-a`。

```sh
BEDWYN_TOKEN="$BEDWYN_CLIENTS_READER" BEDWYN_URL=http://127.0.0.1:8080/mcp \
  python3 bench/codex_smoke.py
```

要把同一入口加入自己的 Codex CLI，在客户端终端提供属于该身份的 `BEDWYN_TOKEN`，执行以下命令。配置记录 URL 和环境变量名。打开新会话后，让客户端使用 `get_ticket` 查询 `OPS-42`，核对返回的工单号、实例和序号。

```sh
codex mcp add bedwyn --url http://127.0.0.1:8080/mcp --bearer-token-env-var BEDWYN_TOKEN
```

要修改授权，重新导入、试调用，再发布新的 `subjects`。要撤销工具，执行下列请求。已连接的客户端从下一次列举或调用起使用新的权限。用 `kill "$gateway_pid"` 可结束本次网关，工单服务在第一个终端用 Ctrl+C 结束。

```sh
admin -X DELETE "$admin_url/tools/get_ticket"
```

## 通过 Nginx 对外提供 MCP

在同一台主机上让 Bedwyn 监听 `127.0.0.1:8080`。将 [MCP 路由配置](../deploy/nginx/mcp.conf) 放到 `/etc/nginx/bedwyn-mcp.conf`，并在 Nginx 的 `http` 块里添加以下配置。替换公网域名和证书路径。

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

运行 `nginx -t` 检查配置后重新加载 Nginx。MCP 客户端连接 `https://mcp.example.com/mcp`，继续使用各自的服务令牌。转发配置会将后端的 `Host` 设为回环地址，符合 MCP SDK 的默认校验。管理 API 通过 Bedwyn 的回环地址操作。

在安装了 Nginx、OpenSSL、Go 和 uv 的机器上执行 `bash bench/local.sh proxy`，可以使用临时证书复现代理验收。

## 文件与发布状态

- 支持单文件 OpenAPI 3.0.x、3.1.x 的 YAML 或 JSON，按 `operationId` 选择一个返回 `application/json` 的 GET。可使用文件内的 `$ref`。首版接受独占一个路径段的必填字符串参数，可声明枚举、正则和长度限制。查询参数、请求体以及需要出站凭据的操作目前不支持。
- 试调用使用管理员配置的上游地址。发布版本保存实际试读过的上游基地址、工具定义和获准的服务名。后续修改默认上游只影响新草稿。服务凭据由网关从配置读取，单个客户端只需持有自己的令牌。
- 发布状态默认写入 `.local/openapi/catalog.json`，路径可通过 `BEDWYN_CATALOG_FILE` 指定。一份文件由一个运行中的网关持有。重启会恢复已发布的目录与权限。导入、试调用或发布失败时，上一个已发布版本继续提供服务。
- 草稿从导入起保留 30 分钟，超时会自动回收。发布或撤销改变版本时，旧草稿的工具定义会立即释放，短期保留编号以返回 HTTP 409。网关最多保留 128 条草稿记录，满额时优先移除旧版本记录。若全部是有效草稿，新工具的导入会返回 HTTP 429，同名工具仍可重新导入。

## 诊断

| 现象 | 检查项 |
|---|---|
| HTTP 401 / 403 | 401 表示令牌缺失或未知。403 表示已识别的身份访问了另一类入口，检查客户端 URL 与令牌是否成对 |
| 发布返回 409 | 确认当前草稿最近一次试读成功。如果期间有其他发布或撤销，重新导入并试读 |
| 草稿返回 404 或导入返回 429 | 草稿不存在或已回收时需重新导入。达到有效草稿上限时，可发布现有草稿，或等其中一份超时后再导入 |
| 试读返回 502 / 504 | 502 时检查上游路径、响应状态、JSON 类型与 64 KiB 上限。504 表示超过 40 秒上游期限 |
| 客户端找不到工具 | 用管理员读取 `/admin/openapi/publication`，核对版本、工具名和 `subjects`，再用相同服务令牌列举 |
| 启动时目录无法加锁 | 确认旧进程已经退出，并检查目录读写权限。锁随持有进程关闭而释放 |
