# API 端点

本文给客户端接入所需的稳定摘要。完整字段与行为差异见根 README 的 [API 端点](../README.md#-api-端点)、[不内置 Responses API](../README.md#不内置-responses-api)、[搜索端点](../README.md#搜索端点与余额刷新) 与 [客户端错误契约](../README.md#客户端错误契约)。

## 鉴权

### 网关端点

- `/v1/*` 与 `/status` 支持两套并存密钥源：面板「**API 密钥**」创建的托管多密钥（`data/api-keys.json` 中存 SHA-256 摘要，带独立 `id`/`name` 归因），以及尚未清空时的顶层 `config.json` `api_key` / `WB2A_API_KEY` 兼容密钥。默认通过 `Authorization: Bearer <secret>` 校验（常量时间比较）；仅 `/v1/search/messages` 额外接受 Anthropic 风格的 `x-api-key: <secret>`，`x-api-key` 优先、缺失时回落 Bearer。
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
| `/v1/search/messages` | POST | Anthropic Messages 形态的**搜索**端点；`x-api-key` 或 Bearer |
| `/v1/search` | POST | 上游原文结构的搜索端点；Bearer |
| `/v1/tools/search` | POST | DeepSeek Search 兼容搜索端点；Bearer |
| `/v1/tools/fetch` | POST | DeepSeek Fetch 兼容抓取端点；Bearer |
| `/v1/fetch` | POST | 与 `/v1/tools/fetch` 等价的别名端点；Bearer |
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
- `GET /panel/api/models` 与 `POST /panel/api/models/refresh` 返回 `availability` 映射（按 `realm:model` 汇总各模型持久化可用性结论与实时整池锁状态）；`POST /panel/api/models/availability/clear`（body `{"realm","model"}`，需控制台会话与 `X-WB2A-CSRF: 1`）清除该模型的持久化 `11158`/`11102` 拒答记录与内存负缓存，不影响 `6004`/`6000` 限流冷却。

### 明确不支持

- `/v1/messages` 不提供 Anthropic 模型对话。它是留给未来对话转发的路径；当前 `messages.go` 实现 `/v1/search/messages` 搜索兼容壳；`/v1/search` 与 `/v1/tools/search` 在 `search_http.go` 中实现；`/v1/tools/fetch` 与 `/v1/fetch` 在 `fetch.go` 中实现。
- `/v1/responses` 不提供（`404`）。Responses ↔ chat 的协议转换交给用户自己的网关完成，见下文「不内置 Responses API」。

## 请求体限制

| 路径 | 上限 | 超限行为 |
|---|---|---|
| `/v1/chat/completions` | 64 MiB | 网关直接 `413 request_too_large` |
| `/v1/search/messages` | 1 MiB | 网关直接 413 |
| `/v1/search` | 1 MiB | 网关直接 413 |
| `/v1/tools/search` | 1 MiB | 网关直接 413 |
| `/v1/tools/fetch` | 1 MiB | 网关直接 413 |
| `/v1/fetch` | 1 MiB | 网关直接 413 |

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

## 搜索与抓取端点

三个搜索入口共享上游 `/agenttool/v1/search`，两个抓取入口共享上游 `/agenttool/v1/webfetch`；
它们复用账号池选号 / 在途租约 / token 刷新 / 错误冷却，默认使用 CN；没有显式选域时，
CN 可重试失败耗尽后回退 Global。显式 `realm` 或 `model` 的 `cn:` / `global:` 前缀禁用回退；
上游明确表示 `upstream_busy` / `model_busy` 时按既有 fail-fast 语义不跨域放大请求。
所有入口请求体上限均为 1 MiB。

### `POST /v1/search/messages`（Anthropic Messages）

- 鉴权：`x-api-key: <secret>` 或 `Authorization: Bearer <secret>`。
- `tools` 必须声明 web_search（`type` 以 `web_search` 开头或 `name` 为 `web_search`）。
- 搜索词取最后一条 user 消息；固定前缀 `Perform a web search for the query:` 会剥离。
- 可额外发送网关扩展 `realm`（`cn` / `global`）；它与 `model` 的域前缀一样会禁用自动回退。
- `max_uses` 可选且必须为正数；本端点每次只执行一次搜索。
- `allowed_domains` / `blocked_domains` / `freshness` / `user_location` 上游未实现，
  本端点返回 `400 unsupported_parameter`，不会静默失效。
- 结果在 `web_search_tool_result.content[]`；摘要走 `text.citations[].cited_text`。
- 这是面向搜索 provider 的兼容壳，不生成模型回答或完整 `server_tool_use` 序列；客户端消费结果块与 citations。

### `POST /v1/search`（上游原文结构）

请求示例：

```json
{"query":"golang","max_results":5,"realm":"cn"}
```

成功响应保持上游扁平结构（`query` / `type` / `results` / `total_results` / `provider` /
`response_time_ms`）。`query` 使用上游原生 2–128 个 Unicode 字符；`max_results` 省略或 `0` 时回落 5，超过约 10 条上限会收敛到 10。

### `POST /v1/tools/search`（DeepSeek Search 兼容）

请求支持 `query`、`count`、`ori_question`、`localization`、`realm`、`model`：

```json
{"query":"OpenAI 最新模型","count":5}
```

- `query` 为 1–128 个 Unicode 字符；`count` 为 1–50，未传默认 10；显式 `0` 会返回 `400`，上游实际返回仍约受 10 条上限约束。
- `ori_question` / `localization` 是 DeepSeek wire 字段，但上游搜索没有原始问题重排和地域参数；非空值明确返回 `400 unsupported_parameter`，空 `ori_question` 仍按非法请求返回 `400`，不会静默忽略。
- `need_content=true` 返回 `400 unsupported_parameter`，请使用 `summary` / `snippet`；需要整页正文请调用 `/v1/tools/fetch` 或 `/v1/fetch`。
- 响应为 `{"results":[...]}`，每行包含 `rerank_score / title / url / snippet / summary /
  content / site_name / site_icon / date / authority`。
- 上游空 URL 卡片会改写为 Bing 查询链接并带 `#card-N`，避免客户端丢弃卡片。

### `POST /v1/tools/fetch` / `POST /v1/fetch`（DeepSeek Fetch 兼容）

两条路径等价，均调用上游 `/agenttool/v1/webfetch`，返回 DeepSeek Fetch API 形状：

```json
{"url":"https://example.com/article"}
```

成功响应：

```json
{"title":"Example article","content":"# Example article\n\nArticle content."}
```

- `url` 必填，1–8192 个 Unicode 字符，必须为带 host 的 http/https 绝对地址，且不能携带用户名/密码。
- 只支持 `url` 与网关扩展 `realm` / `model`；出现 `prompt` / `max_length` / `timeout` / `format` / `model_name` 时返回 `400 unsupported_parameter`。
- 上游请求体固定为 `{"url":...,"format":"markdown","prompt":"","timeout":20,"max_length":100000}`；请求头复用搜索出站头族，并在 UID 非空时额外携带 WebFetch 专用的 `X-Wb-Uid`。单次上游调用 30s 总超时、响应体上限 4 MiB。
- 上游 `content` 缺失、非字符串或为空、或响应超过 4 MiB 时返回 `502 upstream_error`，不罚号、不轮转；上游超时立即止损返回 `504 upstream_timeout`，不罚号、不跨域轮转。
- 上游 `15021/15022`（目标域被拒/不可达）返回 `502 upstream_error` 并保留上游原文；不继续轮转同域账号，未显式选域时尝试另一域；显式 `realm` / `model` 域前缀不回退。
- 抓取请求进入请求记录与请求指标（模型列 `WorkBuddy抓取工具`），不进入搜索用量统计。

### 搜索用量

搜索用量按**认证通过的客户端请求**计数，重试不重复计数；参数校验失败计失败，鉴权失败
不计。`GET /panel/api/usage` 的 `search` 字段返回 `requests / errors / success_rate /
avg_latency_ms`；搜索同时进入总量、域、账号、密钥和时序，但不进入模型明细、token 或
积分统计。抓取请求不混入该统计，只进入请求记录与请求指标。

## 错误契约

所有主路由错误带 `X-Request-Id`。OpenAI 形状：

```json
{"error":{"message":"...","type":"invalid_request_error","param":"query","code":"invalid_request"}}
```

Anthropic 搜索错误：

```json
{"type":"error","error":{"type":"invalid_request_error","message":"...","details":{"error_code":"unsupported_parameter","param":"allowed_domains"}},"request_id":"..."}
```

DeepSeek 搜索/抓取错误使用标准 `error.type/param/code`，网关稳定码放在 `error.gateway_code`。

| HTTP | 语义 / 常见 code |
|---|---|
| 400 | 请求参数或模型确定性不可用：`invalid_request`、`unsupported_parameter`、`model_unavailable` |
| 401 | `invalid_api_key` |
| 413 | `request_too_large` |
| 429 | 可重试限流：`rate_limit_exceeded` / `model_busy`，读 `Retry-After` |
| 502 | 上游凭据/服务端/网络/抓取目标失败：`upstream_credentials_exhausted`、`upstream_server_error`、`upstream_not_found`、`upstream_unavailable`、`upstream_error` |
| 503 | 本地无可用账号或上游容量/风控：`no_healthy_account`、`upstream_busy`、`upstream_waf_blocked` |
| 504 | `upstream_timeout` |

模型级全池 `6004/6000` 是 `429 rate_limit_exceeded`（可重试）；`11102/11158` 是
`400 model_unavailable`（换模型/排查权限）。两者混合时按可重试的 `429` 处理。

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