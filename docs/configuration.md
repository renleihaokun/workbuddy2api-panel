# 配置参考

**单一事实来源**：字段的完整默认值与结构见 [`config.example.json`](../config.example.json)；加载、校验与热生效逻辑见 `cmd/server/config.go`、`cmd/server/main.go`。根目录 [README 配置说明](../README.md#配置说明) 提供逐字段语义与注意事项。本文只维护分组索引和容易踩错的约束，避免第三套完整副本。

## 加载顺序与安全底线

1. 内置默认值；
2. `-config` 指定的 JSON；
3. 非空 `WB2A_*` 环境变量覆盖。

保存时走“深合并 + 原子替换”，保留未知键。未识别的枚举值应显式报错，而不是静默回落默认；修改后以实际启动日志 / 面板为准。

- `api_key` 与 `data/api-keys.json` 共同决定网关 `/v1/*` 与 `/status` 是否鉴权：只要托管多密钥仓库里存在任意密钥（哪怕全部禁用），或顶层 `api_key` 非空，网关就拒绝无认证请求；两者皆空时才直接放行。控制台是否开放由 `panel.auth.mode` 独立决定（空 mode 下有 `api_key` 走 legacy；没有 `api_key` 时实际是 `none`，控制台开放；显式 `none` 只是把这一状态写明）。公网或共享网络下两者都必须有凭据。
- `panel.auth.password_hash` 是控制台密码的 PBKDF2 哈希，不是明文；用 `./wb2api -hash-password` 生成。`password` 模式下为空 = 控制台锁定（网关 API 不受影响）。
- `config.json`、`auths/`、`data/`（含 `data/api-keys.json` 与 `data/panel-sessions.json`）均可能含敏感信息，不能提交。
- `auth_dir`、`state_file` 的相对路径按进程工作目录解析；容器部署要对齐 `/app` 挂载。

## 字段分组

| 分组 | 主要字段 | 说明 |
|---|---|---|
| 监听与凭据 | `listen`、`api_key`、`auth_dir`、`state_file`、`dns_servers` | `api_key` 兼作兼容全局网关密钥（推荐在面板「API 密钥」管理多把密钥）；装配期字段改动通常需重启 |
| 入站服务器 | `server.read_timeout` | 覆盖请求读取（含 body 上传）；`0` = 不限制 |
| 面板 | `panel.package_detail_limit`、`panel.auth.*` | 积分构成页默认展开包数；控制台独立登录（模式 / PBKDF2 哈希 / 会话 / Cookie / 登录限流） |
| 日志 | `logging.request_archive_*`、`logging.request_client_info` | 请求元数据 JSONL，不含正文 / Authorization |
| 冷却 | `cooldown.soft_rate`、`cooldown.soft_rate_max` | 软限流基数与指数退避封顶 |
| 排程 | `schedule.*` | 六类 hourly 任务、余额刷新、补领清扫、夜间静默窗口、账号级抖动 |
| 上游 | `upstream.*` | 超时、身份模式、UA、设备 token、`env_proxy`（默认直连；客户端 IP/反代头不透传） |
| 功能开关 | `features.*` | 指纹清洗与 system→user 搬移兜底 |
| 模型 | `models.hidden`、`models.id_style`、`models.realm_name_prefix` | 列表过滤、域前缀写法、显示名 |
| 提示词 | `prompt.mode`、`prompt.file` | `passthrough` / `custom` / `append` |
| 账号池 | `pool.*` | 并发、熔断、降权、积分保底、跨域回退、401 求证 |
| 会话粘性 | `session_sticky.*` | 绑定 TTL 与 GC |
| Redis | `upstash.*` | 可选状态镜像；空 = 纯内存 |

## 容易踩错的字段

### `panel.auth.*` 控制台独立登录

- `mode`：空串是迁移默认——有 `api_key` 时走 `legacy_api_key`（控制台仍可用 api_key 登录），没有则 `none`；显式 `password` 才是“独立密码 + 会话 Cookie”，此时 `api_key` 不能进控制台。
- `password_hash`：`pbkdf2-sha256$<iter>$<salt>$<hash>`，由 `./wb2api -hash-password` 生成；`password` 模式下为空会让控制台锁定（启动日志有 ERROR），但网关 API 照常。恢复方式见 [operations.md](operations.md#控制台密码与锁定恢复)。
- `session_ttl` / `session_idle`：绝对过期 / 空闲过期（默认 `"720h"` / `"0"`，即 30 天有效期、关闭空闲过期）；会话 SHA-256 摘要持久化至 `data/panel-sessions.json`，重启进程自动保留未过期登录。在面板「控制台安全」单独调整时长时保持当前会话在线，不强制重登。
- `cookie_secure=auto` 依赖反代传 `X-Forwarded-Proto`；本机 HTTP 直连请保持 `auto` 或显式 `false`，否则浏览器不会回传 Secure Cookie，表现为“登录成功又立刻回登录页”。
- `legacy_api_key` 只是迁移/逃生模式；生产应尽快在面板「控制台安全」切到 `password`。

### 多 API 密钥与兼容全局 `api_key`

- 网关在面板「**API 密钥**」管理多把独立 `wb-...` 密钥（只存 SHA-256 摘要到 `data/api-keys.json`，新建时仅返回一次明文），支持命名、启停、吊销，并在请求归档与用量页按密钥统计。
- 只要托管多密钥仓库里存在至少一把密钥，即使全部被禁用也保持 **fail-closed（回 401）**，不会退化成不鉴权放行。
- 顶层 `api_key` 与 `WB2A_API_KEY` 继续作兼容密钥保留，可在「API 密钥」页确认状态并手动清空（受 `WB2A_API_KEY` 覆盖时界面只作提示）。任何网关密钥（含多密钥与顶层 `api_key`）在 `password` 模式下均不可进入 `/panel/api/*`。

### `models.hidden` / 上游 `disabled` 的区别

- `models.hidden` 是**我们**的黑名单：`/v1/models` 列表过滤 + 点名调用 400 + 面板模型页同步过滤（页头显示已隐藏条数）。裸名藏两域，`cn:` / `global:` 只藏该域，热生效。
- 上游 `disabled` 是**上游**写在模型对象上的下架标记：两条目录路（`/v3/config` 与企业端点）都已按它剔除，不需要也不应该手工抄进 `models.hidden`。
- 想让列表更清爽，优先加 `models.hidden`（不重启）；想确认上游到底下架了什么，用 `cmd/catalogprobe`（见 [operations.md](operations.md#8-上游目录与端点取证cmdcatalogprobe)）。

### `pool.verify_session_on_401` / `pool.session_verify_interval`

- 默认 `true` / `60s`，热生效。
- 401 先用 refresh 端点求证：Alive / Dead / Inconclusive；只有 Dead 计入连续失败。
- 出问题时设为 `false` 可退回“401 直接计数”的旧行为。

### `upstream.identity_mode`

- 默认空串（运行时按 `capture` 处理）；合法值 `capture` / `legacy`（`compat` 是 legacy 的兼容别名）。
- 拼错会启动失败，不会静默回落。
- 热生效；`legacy` 用于逐字节回退旧出站形态。

### `schedule.jitter_minutes`

- 默认 `45`；显式 `0` 关闭。
- 只影响定时排程，不影响面板手动“立即签到 / 上报 / 保活”。
- 任务按服务端本地时区解释，裸机部署请显式设置 `TZ`。

### `schedule.quiet_hours` / `balance_refresh_minutes` / `task_sweep_minutes`

- `quiet_hours` 默认 `"00:00-08:00"`（按服务端本地时间），仅暂停高频周期轮询（`balance_refresh` 与 `task_sweep`），窗口结束时带 0–5 分钟随机偏移恢复；不影响整点签到 / 保活 / 成长队列与面板手动触发。填 `""` 或 `"off"` 关闭，热生效。
- `balance_refresh_minutes` 与 `task_sweep_minutes` 默认均为 `60`，且运行期叠加 ±20% 周期抖动与连续 3 个账号 401 提前中止 + 保护性指数退避（间隔 <1h 从 1h 起跳、≥1h 按 2 倍递增至 2h → 4h → 6h，上限 6h）。
- `schedule.include_disabled_in_tasks` 打开时仅覆盖人工禁用（`manual`）账号，`session_dead` 与 `banned` 终态账号始终跳过不打上游。

### `schedule.keepalive_renew_before`

- 默认 `"168h"`（7 天）；`"0"` 表示每次保活都刷新。
- **同时影响定时保活排程与面板手动「全部保活」**：access token 剩余有效期高于该阈值（或已知 RT 已死但 AT 仍可用）时跳过刷新，减少无谓的 OAuth 轮换与集中刷新特征；强制单号刷新请使用账号行「刷新」。

### `pool.batch_concurrency` / `pool.batch_delay_min_ms` / `pool.batch_delay_max_ms`

- 默认 `1` / `800` / `2000`，全部**热生效**。
- 控制面按账号扇出的任务默认严格串行，并在相邻账号间插入随机 `[min, max]` 停顿，避免同出口 IP 在同秒集中触发多号行为簇。显式设 `0` 可关闭停顿。

### `upstream.legacy_catalog_probe`

- 默认 `false`（仅发当前官方桌面 UA）；设为 `true` 时在 `/v3/config` 额外携带历史 `CodeBuddyIDE` / `CLI` UA 补全模型目录。

### `pool.batch_dead_threshold` / `pool.batch_dead_window`

- 默认 `3` / `"10m"`；`0` 表示关闭闸门。
- 滑动窗口内至少 N 个不同账号判 `session_dead` 时自动暂停全部定时后台任务；面板可通过 `POST /panel/api/pool/resume-gate` 恢复。

### 请求体上限

可配置的 `server.max_body_mb` 已移除，但代码仍有固定安全网：

- `/v1/chat/completions`：**64 MiB**；超限网关返回 `413 request_too_large`。
- `/v1/search/messages`：**1 MiB**。
- `/v1/search`：**1 MiB**。
- `/v1/tools/search`：**1 MiB**。
- `/v1/tools/fetch`：**1 MiB**。
- `/v1/fetch`：**1 MiB**。

这不是“无上限”。多图 / 长上下文排障时以代码常量为准：`internal/server/handler.go` 的 `maxChatBodyBytes`、`internal/server/search.go` 的 `searchBodyLimit`（`messagesBodyLimit` 仅保留旧测试兼容别名）、`internal/server/fetch.go` 的 `fetchBodyLimit`（复用 `searchBodyLimit`）。

### 超时边界

| 字段 | 作用 |
|---|---|
| `upstream.timeout_seconds` | 短 RPC 总时长（刷新 / 签到 / 余额 / 模型列表） |
| `upstream.header_timeout_seconds` | 聊天 SSE 首字节前；空 = 回落 timeout |
| `upstream.idle_timeout_seconds` | 聊天 SSE 流中空闲；不是总时长 |

聊天流使用 `Timeout=0` 的专用 client，**没有总时长上限**；不要用 `idle_timeout_seconds` 推断长输出会被总超时掐断。抓取端点固定单次上游调用 30s 总超时、4 MiB 响应上限（不可配置）；超时返回 `504 upstream_timeout`，响应超限返回 `502 upstream_error`。

## 修改配置时

```bash
# JSON 语法
python -m json.tool config.example.json >/dev/null

# 文档 / 示例 / README 一致性（仓库脚本，无第三方依赖）
node scripts/check-docs.js
```

新增配置字段时，同一提交内至少更新：

- `cmd/server/config.go` 的结构体与 `Default()` / `normalize()`；
- `config.example.json`；
- 根 README 的字段速查；
- 本文分组或“容易踩错”说明（若涉及运维语义）。
