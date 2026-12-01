# Bedwyn

[English](README.md)

Bedwyn 是用 Go 编写的轻量级 MCP 工具网关。平台工程师可以把已有 HTTP API 的只读操作发布到统一的 `/mcp` 入口，并决定每个服务身份能发现和调用哪些工具。网关和管理 API 编译成一个可执行文件。运行时只需配置凭据、一个可写目录和可访问的上游。

## 第一次运行

从仓库根目录执行下列命令。工具链使用 Go 1.27.4，协议层使用官方 MCP Go SDK v1.9.0，依赖版本记录在 `go.mod` 和 `go.sum`。macOS 可用 `brew install go gopls` 安装编译器、格式化工具和编辑器语言服务，本机已验证 gopls v0.24.0。端到端验收还使用 Python 3.11+ 和 uv。[Go 发行记录](https://go.dev/doc/devel/release) · [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk)

```sh
go version
go test ./...
bash bench/local.sh openapi
```

脚本启动独立的 Go 工单服务和网关，导入示例 OpenAPI，向上游试读，随后给 `reader` 发布 `get_ticket`。看到 `reader get_ticket OPS-42`、`observer denied` 和 `v4 revocation survived restart` 即通过。安装了 Codex CLI 时，还会读回 `CODEX-42` 的上游实例和序号。每次运行使用独立目录、动态端口和临时令牌。[逐步接入自己的 HTTP API](docs/openapi_zh.md)

## 构建与配置

```sh
mkdir -p bin
CGO_ENABLED=0 go build -trimpath -o bin/bedwyn ./cmd/bedwyn
bin/bedwyn -version
```

配置后执行 `bin/bedwyn`。首次启动创建空目录，工具经管理员试读和授权发布后可用。

| 设置 | 用途 |
|---|---|
| `BEDWYN_ADMIN_TOKEN` | 管理 API 的 bearer 令牌 |
| `BEDWYN_CLIENTS_<NAME>` | 至少配置一个服务身份，变量名后缀转成小写，例如 `READER` 对应 `reader`。各身份及管理员需使用不同令牌 |
| `BEDWYN_UPSTREAM_URL` | 新草稿的 HTTP(S) 上游基地址，可带路径前缀。默认 `http://127.0.0.1:18081` |
| `BEDWYN_CATALOG_FILE` | 发布目录的本地 JSON 文件，默认 `.local/openapi/catalog.json` |
| `BEDWYN_ADDR` 或 `-listen` | HTTP 监听地址，默认 `127.0.0.1:8080`，命令行优先 |

MCP 客户端连接 `http://127.0.0.1:8080/mcp`，携带自己服务身份的 bearer。管理 API 位于 `/admin/openapi`。目录只保存工具定义、试读过的上游地址、发布版本和服务名。对外部署可使用 [Nginx TLS 配置](docs/openapi_zh.md#通过-nginx-对外提供-mcp)，由代理公开 `/mcp`，管理员仍通过回环地址管理工具。

## 开发验证

| 命令 | 验证内容 |
|---|---|
| `go test -race ./...` 和 `go vet ./...` | 竞态、并发发布、失败回退、输入校验、取消传递和静态检查 |
| `bash bench/local.sh smoke` | 用 Python MCP SDK 从正式入口发现工具、读取两张工单并校验参数和匿名访问 |
| `bash bench/local.sh codex` | 用本地 Codex app-server 发现工具并发起真实调用，校验上游返回的 `CODEX-42` |
| `bash bench/local.sh openapi` | 从文件导入到发布、授权转移、撤销和重启恢复 |
| `bash bench/local.sh proxy` | 使用本地证书和真实 Nginx 验证 MCP 调用、公网 Host 转发、匿名 401 和管理入口 404 |
| `bash bench/local.sh latency` | 完成一次 30 秒报表调用，再用 k6 测量当次直连与经网关的工单延迟。支持 `RATE`、`DURATION`、`VUS` |

脚本结束时会关闭启动的进程。日志及当次测量样本在脚本打印的 `.local/runs/` 目录。Codex 用例显式选择工具，无需发起模型对话。远程 MCP 上游发现、快慢调用隔离和多实例负载均衡在下一阶段开发。[架构与 v0.1 验收计划（英文）](docs/v0.1.md)

项目文档和用户可见的提示默认使用英文。提供简体中文译本时，文件名使用 `_zh.md` 后缀。

## 许可证

[MIT](LICENSE)
