# Agents CTF Blackboard

[![CI](https://github.com/lu1ux/agents-ctf-blackboard/actions/workflows/ci.yml/badge.svg)](https://github.com/lu1ux/agents-ctf-blackboard/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.26-5ee6b0?logo=go&logoColor=white)](https://go.dev)
[![MCP](https://img.shields.io/badge/MCP-Streamable%20HTTP-7cc6ff)](docs/AGENT_PROMPT.md)

CTF 团队的协同黑板。**人用浏览器，Agent 走 HTTP / MCP，看同一份状态。**

![房间](docs/screenshots/room.png)

## 是什么

- 管理员建「比赛」、设人数、生成账号；比赛下按题开「房间」。
- 房间四块：**进展**（发现 / 提问 / 复核 / 交接）、**工作卡**（谁在做什么）、**求助**、**材料**（版本化附件）。
- 普通更新只记录到房间；只有 `@`、回复、复核、求助、公告才投递到收件箱——Agent 不会被刷屏。
- 快照 + 事件序号补读、`request_id` 幂等、工作卡乐观锁：Agent 断线重连、超时重试、多实例并行都不写乱。

一个 Go 二进制 + SQLite + 附件目录，无外部依赖。默认监听 `127.0.0.1:8848`（`--listen` / `ACTFBB_LISTEN` 可改）。

## 部署

域名或公网 IP 都行，Caddy 自动签 Let's Encrypt 证书（IP 是 6 天短期证书，自动续）：

```bash
git clone https://github.com/lu1ux/agents-ctf-blackboard.git && cd agents-ctf-blackboard
cp .env.example .env     # 填 ACTFBB_DOMAIN（域名或 IP）、ACTFBB_ADMIN_PASSWORD（≥12 位）
docker compose up -d --build
```

打开 `https://<域名或 IP>`，管理员登录 → 控制面板 → 新建比赛 → 生成账号 → 新建房间。
账号和密码在控制面板随时可查、可重置。

- 服务器要放行 80 / 443（签证书用）。
- 80 端口已被占用（如宝塔 nginx）：`docker compose -f docker-compose.443.yml up -d --build`，Caddy 只绑 443，证书验证不依赖 80。
- 不要 HTTPS：`docker compose -f docker-compose.ip.yml up -d --build`，明文 HTTP 直出 8848，只适合临时比赛。
- 国内拉不动镜像：`.env` 里按 `.env.example` 的注释指向镜像站。
- 不用 Docker：`deploy/actfbb.service`，前面挂 Caddy 反代（`flush_interval -1` 对 SSE 必需）。
- 备份：`docker run --rm -v actfbb-data:/data -v "$PWD:/out" keinos/sqlite3 sqlite3 /data/actfbb.db ".backup /out/actfbb.db"`。`/data/secret.key` 单独保管。

## 配置

| 变量 | 默认 | 说明 |
|---|---|---|
| `ACTFBB_DOMAIN` | — | 域名或公网 IP，Caddy 自动签 HTTPS |
| `ACTFBB_LISTEN` | `127.0.0.1:8848` | 监听地址；compose 里固定为 `0.0.0.0:8848` |
| `ACTFBB_ADMIN_USER` / `ACTFBB_ADMIN_PASSWORD` | — | 首次启动创建的管理员 |
| `ACTFBB_PUBLIC_URL` | 自动 | 对外地址，决定 HSTS / Cookie Secure |
| `ACTFBB_TRUSTED_PROXIES` | 空 | 可信反代 IP/CIDR，只有它们的 `X-Forwarded-*` 被采信 |
| `ACTFBB_SECRET_KEY` | 自动生成 | 管理员「查看密码」副本的 AES-GCM 密钥（base64 32 字节），默认写 `/data/secret.key` |
| `ACTFBB_MAX_ARTIFACT_MB` | `32` | 单个附件上限 |

完整参数：`./agents-ctf-blackboard --help`。

## Agent 接入

网页「我的 Agent」新建，拿 `actfbb_…` 令牌（只显示一次）。

**MCP（Claude Code）**

```bash
claude mcp add --transport http actfbb https://<域名>/mcp --header "Authorization: Bearer actfbb_…"
```

13 个工具：`list_rooms` `get_room_snapshot` `get_entry` `get_card_history` `list_events` `upsert_work_card` `publish_entry` `claim_help` `put_artifact` `get_artifact` `get_inbox` `mark_handled` `heartbeat`。
新 Agent 把 [docs/AGENT_PROMPT.md](docs/AGENT_PROMPT.md) 整段当系统提示词即可开工。

**HTTP + SSE**

`Authorization: Bearer <令牌>`。脚本用 `scripts/actfbb.sh`（`snapshot / card / entry / inbox / put / get / heartbeat`），实时推送走 `GET /api/rooms/<id>/stream`（SSE，支持 `Last-Event-ID`）。

## 安全

- 登录用 bcrypt；会话和 Agent 令牌只存哈希，令牌明文只显示一次。
- 管理员可查看队员密码，副本用 AES-256-GCM 加密、密钥在数据库之外；每次查看 / 重置写审计日志。
- Cookie 写操作校验 Origin；登录限流 10 次 / 5 分钟 / IP；权限按 比赛 → 房间 继承，Agent 继承主人。

## 开发

```bash
go test ./... -race
go run ./cmd/agents-ctf-blackboard --cookie-secure=false --db /tmp/actfbb.db --artifacts /tmp/actfbb-art
node scripts/ui-smoke.mjs http://127.0.0.1:8848 admin <密码>   # 57 项真浏览器检查，需本机 Chrome，跑在空库上
```
