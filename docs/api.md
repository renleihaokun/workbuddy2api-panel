# API 端点

本文给客户端接入所需的稳定摘要。完整字段与行为差异见根 README 的 [API 端点](../README.md#-api-端点)、[不内置 Responses API](../README.md#不内置-responses-api)、[搜索端点](../README.md#搜索端点与余额刷新)。

## 鉴权

### 网关端点

- `/v1/*` 与 `/status` 支持两套并存密钥源：面板「**API 密钥**」创建的托管多密钥（`data/api-keys.json` 中存 SHA-256 摘要，带独立 `id`/`name` 归因），以及尚未清空时的顶层 `config.json` `api_key` / `WB2A_API_KEY` 兼容密钥。均通过 `Authorization: Bearer <secret>` 校验（常量时间比较）。
- **fail-closed 边界**：只要存在至少一把托管密钥，即使全部被设为禁用，网关也会拒绝所有未携带启用中有效密钥的请求（401），不会回落到“开放不鉴权”；只有托管密钥为空且顶层 `api_key` 为空时才直接放行（只适合完全隔离的本机环境）。
- 网关 API 密钥只拥有 `/v1/*` 与 `/status` 权限，在 `password` 模式下永远不能调用 `/panel/api/*`。
- `/healthz` 恒无鉴权。

### 控制台（`/panel/api/*`）

控制台与网关已解耦，**不再复用 api_key**：

- `password` 模式：先 `POST /panel/api/auth/login`（body `{"secret":"..."}`）拿 HttpOnly 会话 Cookie（`SameSite=Lax`，摘要持久化在 `data/panel-sessions.json`），后续请求带 Cookie；非 GET 写操作另需 `X-WB2A-CSRF: 1`。`Authorization: Bearer <api_key>` 会得到 401。
- 控制台密码/模式与会话超时策略只能走 `POST /panel/api/auth/password`（仅调整 `session_ttl` / `session_idle` 且不改密码时，会保留当前会话不踢出）；通用 `POST /panel/api/config` 收到 `panel.auth` 会返回 400，避免会话被盗后直接改鉴权。
- 网关多密钥管理走 `GET /panel/api/keys`（返回列表、`persist_blocked`、`legacy_config_key_set`、`env_key_override`、`can_clear_legacy`）、`POST /panel/api/keys`、`POST /panel/api/keys/{id}/update`、`POST /panel/api/keys/{id}/delete` 与 `POST /panel/api/keys/clear_legacy`（清掉 `config.json` 顶层兼容 `api_key`；若受 `WB2A_API_KEY` 覆盖则拒绝）。
- 批量掉号风控闸门恢复走 `POST /panel/api/pool/resume-gate`。
- `legacy_api_key` 模式：仅迁移/逃生用，Cookie 或 Bearer `api_key` 都接受。
- `none` 模式：无鉴权，仅隔离环境。
- `GET /panel/api/auth/state` 公开，返回模式与是否已登录，不含任何秘密。
- `GET /panel/api/config` 已脱敏：不含 `api_key` / `password_hash`，只给 `api_key_set` / `panel_password_set`。

## 端点总览

| 端点 | 方法 | 用途 |
|---|---|---|
| `/v1/chat/completions` | POST | OpenAI 兼容聊天补全；流式 / 非流式 |
| `/v1/models` | GET | 模型目录、能力、上下文 / 输出上限、思考档位 |
| `/v1/search/messages` | POST | Anthropic Messages 形态的**搜索**端点 |
| `/status` | GET | 账号池状态、模型锁池等运维数据 |
| `/healthz` | GET | readiness（空池 / 全不可用返回 503） |
| `/panel/` | GET | 内嵌 Web 控制台（页面本身无秘密；登录层按模式显示） |
| `/panel/api/*` | GET/POST | 控制台接口；`password` 模式用会话 Cookie + `X-WB2A-CSRF: 1`，`legacy_api_key` 才兼容 Bearer |

### 面板只读字段与归因（1.31+ / 1.40+）

- `GET /panel/api/request_logs` 支持 `limit` / `offset` 分页，以及 `outcome` / `key` / `account` / `model` / `upstream_model` / `model_mismatch=1` / `client_ip` / `user_agent` / `q` / `realm` / `err_kind` / `status` / `from` / `to` 过滤；响应含 `total` / `has_more`，条目除 `upstream_model` / `upstream_provider` 外，还按鉴权命中情况记录 `key_id` / `key_name`（1.40+）。
- `GET /panel/api/logs` 支持 `ch=all|chat|task|sys`、`q` 与 `level=warn|err` 过滤；响应含 `entries` 与分频道 `counts`，三个频道各自独立保留最近 500 行。
- `GET /panel/api/credit_history` 支持 `limit` / `offset` 分页与 `uid` / `q` / `dir=in|out` 过滤；响应含 `total` / `has_more`。
- `GET /panel/api/usage` 在 `series_granularity=auto` 时，窗口超过 72 小时或小时点超过 96 个会自动把时序折叠为日点（只影响响应展示，不改 `usage.json` 桶格式）。
- `GET /panel/api/usage` 支持按密钥汇总的 `by_key` 维度（底层写入 `usage.json` 的独立顶层 `key_buckets`，不改动既有 `Buckets` 桶格式以保障回滚兼容）。
- `GET /panel/api/usage` 新增 `by_model_realm`：按「归一域 + 裸模型名」拆行，行上带 `realm` 与该域牌价摘要 `price_note`；`by_model` 仍保持跨域合并口径，只在该模型只出现在一个域时补 `realm` / `price_note`。`credit_by_model` 行上补 `realm`，聚合 key 改为「域 + 模型 + 倍率」；空域在查询期归一为 `cn`，不修改 `usage.json` 桶格式。
- `GET /panel/api/packages` 冷缓存（未扫描）时顶层 `baseline=true`，合成基线行也带 `baseline=true` 且 `packages=null`；扫描完成后 `baseline=false`，`packages=[]` 表示上游确实返回 0 个包，`packages=[...]` 才是逐包明细。前端据此区分「未拉取 / 已扫描无包 / 正常明细」。
- `GET /panel/api/overview` 与 `accounts` 数组透出每账号后台保号心跳（`last_checkin_at` / `last_checkin_status`、`last_balance_at`、`last_keepalive_at` / `last_keepalive_status`、`last_task_at` / `last_task_summary`）以及全池 `batch_dead_gate` 状态。
- `GET /panel/api/channel_health` 新增 `upstreams` / `upstream_totals`（上游实际模型分布）与 `model_mismatches` / `model_mismatch_totals`（请求模型 → 实际模型不一致组合）；这两组只统计 chat（+ 历史 responses）归档，字段语义见根 README 的「上游实际模型与请求不一致」。

### 明确不支持

- `/v1/messages` 不提供 Anthropic 模型对话。它是留给未来对话转发的路径；当前 `messages.go` 只实现 `/v1/search/messages` 搜索兼容壳。
- `/v1/responses` 不提供（`404`）。Responses ↔ chat 的协议转换交给用户自己的网关完成，见下文「不内置 Responses API」。

## 请求体限制

| 路径 | 上限 | 超限行为 |
|---|---|---|
| `/v1/chat/completions` | 64 MiB | 网关直接 `413 request_too_large` |
| `/v1/search/messages` | 1 MiB | 网关直接 413 |

这是进程内存安全网，不是可配置业务上限。多图 / 长上下文排障时先看实际字节数。

## Chat Completions

```bash
curl -sN http://127.0.0.1:7863/v1/chat/completions \
  -H "Authorization: Bearer $WB2API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"deepseek-v4-flash","messages":[{"role":"user","content":"hi"}],"stream":true}'
```

- 上游出站强制 `stream:true`；网关负责非流式聚合。
- SSE 白名单重建，保证一个 `data: [DONE]`。
- 模型名支持 `cn:` / `global:` 前缀；请求侧也接受斜杠写法，展示写法由 `models.id_style` 决定。

## 不内置 Responses API

`POST /v1/responses` 已移除，请求该路径得到 `404`（未注册路由，不鉴权、不读 body、不进请求日志）。曾经的兼容层做的是「入站把 Responses 请求改写成 chat + 出站用垫片把 chat 的 JSON/SSE 翻回 Responses 事件流」。

**协议转换交给用户自己的网关**：在 new-api / gpt-load 这类协议转换网关里把 Responses 请求转成 chat.completions，baseURL 指向本网关的 `/v1/chat/completions`，模型名用网关目录里的 ID（支持 `cn:` / `global:` 前缀）。选号、轮转、冷却、提示词改写、指纹脱敏、原生工具调用标记修复、用量账本全部照常生效。

理由见根 README 的 [不内置 Responses API](../README.md#不内置-responses-api)：协议转换不是反代面板的职责，且要真正接入 Codex 远不止一个 wire 协议的事。

## 搜索端点

`POST /v1/search/messages` 只处理 web_search 搜索，不调用模型对话。客户端（如 DSH 搜索 provider）把搜索 baseURL 指到 `<网关>/v1/search`。

- `tools` 必须声明 web_search；
- 搜索结果在 `web_search_tool_result` block；
- 摘要走 `text.citations[].cited_text`；
- `allowed_domains` / `freshness` / `blocked_domains` 上游静默失效，因此本端点不承诺支持。

## 健康检查

```bash
curl -i http://127.0.0.1:7863/healthz
```

200 / 503 同结构：

```json
{"healthy":2,"total":3,"service":"workbuddy2api"}
```

- 200：至少一个 healthy 且未占满账号；
- 503：没有可用账号或健康判定不通过；
- 响应另带 `X-Service: workbuddy2api`。

用于严格身份校验时，用 `service == "workbuddy2api"`，不要只看 HTTP 2xx。该端点是 readiness，不是进程存活检测。