# 运维手册

生产运维以“先观察、再变更、可回滚”为准。根 README 的 [错误分类与账号处置](../README.md#错误分类与账号处置)、[定时任务](../README.md#定时任务)、[安全与合规](../README.md#安全与合规) 是详细语义来源。

## 1. 备份与恢复

### 必须备份

| 数据 | 路径 | 说明 |
|---|---|---|
| 账号凭证 | `auths/` | 明文 access / refresh token，权限应为 `0600` |
| 池状态 | `data/state.json` | 冷却、禁用、积分、粘性等持久状态 |
| 配置 | `config.json` | 含 `api_key`、设备 token、Upstash 凭据 |
| 用量 / 归档 | `data/` 其余文件 | 取决于是否需要保留历史与价格覆盖 |
| 实测积分单价 | `data/credit-prices.json` | 可删；为空时启动会从 `request-logs` 回填最近 `logging.request_retention_days`（默认 7 天），随后续请求重建 |
| 二进制 / 部署脚本 | `wb2api`、`deploy-wb2api.sh` | 回滚时需要 |

### 最少备份命令

```bash
STAMP="$(date +%Y%m%d-%H%M%S)"
tar czf "wb2api-backup-${STAMP}.tar.gz" \
  auths data config.json
chmod 600 "wb2api-backup-${STAMP}.tar.gz"
```

备份包内有明文 token，不要上传网盘、提交 Git 或放进公共制品库。

恢复时：

1. 先停服务；
2. 恢复 `auths/`、`data/`、`config.json`；
3. 检查权限（凭证 `0600`，目录仅运行用户可写）；
4. 启动并检查 `/status`、日志与账号状态。

## 2. 日常检查

```bash
# 服务与最近日志（systemd 示例）
systemctl status workbuddy-panel --no-pager
journalctl -u workbuddy-panel -n 200 --no-pager

# 容器部署
docker compose ps
docker compose logs --tail=200
```

面板「账号池」「通道健康」「运行日志」优先用于业务判断：

- 账号是否 `disabled` / `needs_relogin` / `refresh_token_dead`；
- 是否有模型级限流锁池；
- 通道拒绝、限流、流中断是否突增；
- 实际服务域与跨域回退是否符合预期。

## 3. 时区与桶迁移

任务按**进程本地时区**解释；看板小时桶也按服务端本地时区分桶。裸机部署必须显式设置 `TZ`：

```ini
# /etc/systemd/system/workbuddy-panel.service.d/50-timezone.conf
[Service]
Environment=TZ=Asia/Shanghai
```

```bash
sudo systemctl daemon-reload
sudo systemctl restart workbuddy-panel
```

已积累 UTC 小时桶时：

```bash
systemctl stop workbuddy-panel
python3 scripts/migrate_tz.py data --apply
systemctl start workbuddy-panel
```

先不带 `--apply` 演练。脚本只平移 `h:` 小时桶；遇到日桶会拒绝，需人工折叠。

## 4. 账号不可用时的处置

| 现象 | 含义 | 操作 |
|---|---|---|
| `session_dead` / 待重登 | refresh token 被明确作废 | 面板“重登”，就地改写凭证并保留 device_token |
| `banned` / 11140 异常行为 | 账号级封禁 | 重登无效，走官方申诉 |
| `refresh_token_dead` 但 AT 仍可用 | 还能服务，但无法续期 | 尽快重登；AT 到期后会退出池 |
| 单次 401 / 12153 | 不足以判定吊销 | 默认先求证；查 `pool.verify_session_on_401` 与日志 |
| 429 / 5xx / 网络错误 | 不是吊销证据 | 不应触发账号禁用 |

详细状态机见 [refresh-token-lifecycle.md](refresh-token-lifecycle.md)；历史掉号的时间线与证据见 [account-loss-log.md](account-loss-log.md)。运行期首次确证 `rt_dead` / `session_dead` / `banned` 时会自动追加记录到 `data/account-loss.jsonl`；触发批量掉号闸门（`pool.batch_dead_threshold`）时会自动暂停定时后台任务，核查后可调用 `POST /panel/api/pool/resume-gate` 恢复。此外，高频周期轮询（`balance_refresh` / `task_sweep`）默认受 `schedule.quiet_hours`（`00:00-08:00`）保护，并在单账号 401 立即短路、同轮累计 3 个账号 401 时提前中止剩余账号且触发保护性指数退避；`include_disabled_in_tasks` 对 `session_dead` / `banned` 终态账号始终跳过。

## 5. 配置变更

在线保存通过面板“配置”页完成，走深合并 + 原子替换。保存后检查返回的“需要重启字段”。

- 能热生效的字段（如 `soft_rate`、`pool.*` 大部分、`features.*`、`prompt.mode`）应观察下一轮请求；
- 装配期字段（如 `listen`、`dns_servers`、`auth_dir`、`state_file`）需重启；
- 修改 `api_key` 后只需更新 `/v1` / `/status` 客户端；`password` 模式下控制台会话不受影响（`legacy_api_key` 模式会因凭据变化让旧会话失效）；
- 修改 `panel.auth.*` 走面板「控制台安全」更稳妥：改密码会让所有旧会话立即失效；
- 修改 `pool.verify_session_on_401=false` 是 401 求证的回滚闸。

配置字段索引见 [configuration.md](configuration.md)。

## 6. TPS 劣化与模型不一致排查

先看请求记录和反代劣化看板的「上游模型与不一致」，再决定要不要怀疑本机：

- **请求记录**：模型单元格下出现“实际 …”= 上游报告的实际模型与请求模型不一致；勾选“只看模型不一致”可收窄。economy 行用 warn 色标出。
- **反代劣化看板 → 上游模型与不一致**：
  - 「上游分布」看每个实际模型的请求、占比、平均 TPS、慢档（<90 tok/s）占比、平均 TTFB、最近一次；
  - 「请求 → 实际」只看不一致组合，含“占该请求模型”的比例、平均 TPS、慢档占比、平均 TTFB、最近一次；有不一致时默认打开这个 tab。
- **口径**：标注率/不一致率只对 chat（+ 历史 responses）归档统计，搜索 / 抓取流量不进分母；TPS 只统计 `TTFB>0` 的流式请求；`unknown` 是上游没报 `usage.quota.model`，不等于标准档。归一化会忽略 realm 前缀、`.`/`_`、checkpoint 后缀，`economy` 仍算不一致。

离线核对（只读，不写文件）：

```bash
python3 scripts/tps-report.py --dir data/request-logs \
  --from 2026-11-26 --to 2026-12-03 --bucket hour
python3 scripts/tps-report.py --dir data/request-logs \
  --from 2026-12-01 --mismatch --by pair
```

脚本统计 chat（+ 历史 responses），默认只算 `TTFB>0` 的流式请求；要把非流式一并算进来加 `--include-sync`。

判读：55–80 tok/s 的慢档通常对应 `deepseek-v4.1-flash-economy`；165–210 是标准档或未标注。若同一小时同网关下不同账号分别落在两档，优先怀疑上游分流，不要先改 `max_in_flight` / flush / nginx 缓冲。

## 7. 常见故障

### `/healthz` 返回 503

这是 readiness：没有 healthy 且未占满的账号，或所有可用账号都不可服务。先看 `/status` 与面板账号池，不要直接判定进程崩溃。容器空池时 unhealthy 是预期行为。

### 登录时报 `permission denied`

容器内 `app` 用户（uid 10001）不能写宿主挂载目录。用 `PUID=$(id -u) PGID=$(id -g) docker compose up -d --force-recreate`，或把 `auths/`、`data/`、`config.json` 的属主调整为运行用户。

### 请求体超限

- chat：网关 64 MiB 安全网，超限直接 `413 request_too_large`；
- search / fetch（`/v1/search/messages`、`/v1/search`、`/v1/tools/search`、`/v1/tools/fetch`、`/v1/fetch`）：1 MiB；
- 不要按“网关无上限”排查，以 `internal/server/handler.go`、`internal/server/search.go` 与 `internal/server/fetch.go` 的常量 / 测试为准。

### 定时任务整点偏 8 小时

进程时区仍为 UTC。按第 3 节设置 `TZ=Asia/Shanghai`；已有桶数据需停服迁移。

### 升级后仍加载旧前端

面板静态资源带内容哈希 ETag 与 `Cache-Control: no-cache`。先硬刷新 / 确认二进制版本；若仍异常，检查反向代理是否自行缓存了 `app.js`。

## 8. 上游目录与端点取证（`cmd/catalogprobe`）

模型列表"突然少了一堆/多了一堆"、或怀疑上游改了接口时，先取证再改配置：

```bash
# 在网关所在机器上执行（与 auths/ 同机）；只发 GET，不发推理请求，不打印 token
go run ./cmd/catalogprobe -auth-dir ./auths                 # CN 域
go run ./cmd/catalogprobe -auth-dir ./auths -realm global    # global 域
go run ./cmd/catalogprobe -auth-dir ./auths -baseline data/catalog-cn.json   # 与上次指纹对比
go run ./cmd/catalogprobe -auth-dir ./auths -write-baseline data/catalog-cn.json
```

看三样东西：

1. **每路的 status** —— `404` = 路径被改；`401/403` = 鉴权/风控拦了；`500` + HTML = 边缘层。
   global 的 `/console/enterprises/personal/models` 自 2026-11 起长期 500，属已知降级（只用 v3 三路）。
2. **信封键**（`data` 段的键）—— 上游新增/删改结构会先在这里显形，即使本版本还没解析那些段。
3. **`disabled` 清单** —— 上游标成下架的模型。两条目录路（`/v3/config` 与企业端点）都按它剔除；
   过滤时进程日志会打 `INFO: [upstream] v3/config 过滤 disabled 模型 N 个…`。

`-public` 会额外发 3 次**无鉴权** GET（`/v3/config`、企业模型端点、`/v2/chat/completions`），
只用来区分"路径没了"与"要鉴权"，默认不开。

## 9. 控制台密码与 TLS 诊断

### 控制台密码与锁定恢复

控制台登录与网关 `api_key` 已解耦。正常改密码走面板「配置 → 控制台安全」；需要离线恢复时：

```bash
# 1) 生成 PBKDF2 哈希（交互输入，不回显、不进 shell 历史）
read -rsp '新的控制台密码: ' WB2API_PANEL_PW; echo
printf '%s\n' "$WB2API_PANEL_PW" | ./wb2api -hash-password
unset WB2API_PANEL_PW

# 2) 把输出填进 config.json：
#    "panel": { "auth": { "mode": "password", "password_hash": "pbkdf2-sha256$..." } }

# 3) 重启服务
sudo systemctl restart workbuddy-panel
```

应急回退：把 `panel.auth.mode` 改为 `legacy_api_key`（前提 `api_key` 非空；为空则同时设置 `api_key`，或改用 `none`）并重启，控制台恢复用 `api_key` 登录；确认新密码可用后再切回 `password`。如果 `password` 模式但 `password_hash` 为空，启动日志会打印 ERROR，控制台锁定、网关 API 不受影响。

### Cookie 与反向代理

- `cookie_secure=auto` 时，服务在“回环反代 + `X-Forwarded-Proto: https`”下会签发 Secure Cookie；nginx 配置已设置该头。
- **Docker 跨容器反代注意**：如果 nginx 在另一个容器，`RemoteAddr` 是网桥地址而不是回环，服务不会信任 `X-Real-IP` / `X-Forwarded-Proto`——限流会退化成“所有客户端共用一个桶”，`auto` 也不会签发 Secure Cookie。要恢复真实 IP 需用 host 网络或把 nginx 放同容器；显式 `panel.auth.cookie_secure=true` 只解决 Secure，限流仍是单桶。
- 如果登录成功却立刻回到登录页，先检查反代是否丢了 `X-Forwarded-Proto`，或显式设 `cookie_secure=false`（仅限本机 HTTP）。
- 控制台会话（仅 SHA-256 摘要）持久化在 `data/panel-sessions.json`（默认 `720h` 绝对有效期、`0` 不启用空闲超时），重启服务不会丢失有效登录态；只有改密码、主动登出或到期才会重新要求输入密码。

### TLS / PQC 诊断

```bash
# 源站（应看到 X25519MLKEM768）
./wb2api -tls-probe "$ORIGIN_HOST:31443"

# 腾讯上游 / 公网 EdgeOne（当前预期 group=X25519，属厂商限制）
./wb2api -tls-probe copilot.tencent.com:443
./wb2api -tls-probe "$EDGE_HOST:443"

# 自签源站可加 -tls-probe-insecure（只影响本次诊断）
./wb2api -tls-probe 127.0.0.1:31443 -tls-probe-insecure
```

2026-12-07 实测：源站 nginx（OpenSSL 3.5.5）默认协商 `X25519MLKEM768`；腾讯上游和 EdgeOne 公网入口只支持 classical，指定 `X25519MLKEM768` 会握手失败。发布新版本后重跑这三条，结果写进变更记录。

### 证书续期检查

源站证书 2027-02-27 到期。续期时优先 ECDSA P-384 叶子，退路 RSA 3072；续期后检查链中**没有 ECDSA P-256 的 CA key**（Chrome 2027-03-15 起不再信任这类 CA）：

```bash
sudo openssl crl2pkcs7 -nocrl -certfile /etc/ssl/oci/fullchain.pem \
  | openssl pkcs7 -print_certs -text -noout \
  | grep -E 'Subject:|Public Key Algorithm|Public-Key'
```

## 10. 回滚原则

1. 二进制回滚：使用最近的 `wb2api.bak-<时间戳>` 或上一 Release 包，替换后重启。
2. 配置回滚：恢复备份的 `config.json`，不要用旧示例覆盖生产密钥。
3. 状态回滚：`data/state.json` 可能已被新版本写入新字段；回滚前先备份当前状态，避免旧版本读取时丢字段。
4. 凭证回滚：不要用过期的导出覆盖 `auths/`；refresh token 会轮换，旧文件可能已失效。