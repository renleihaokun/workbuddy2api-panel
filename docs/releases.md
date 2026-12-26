# 发布与版本

本文说明版本的单一事实来源与发布门禁。详细原理见根 README 的 [发版（自动）](../README.md#发版自动)。

## 单一事实来源

| 事实 | 来源 |
|---|---|
| 服务版本 | `cmd/server/main.go` 的 `appVersion` |
| Git tag | `appVersion` 去掉 `-panel`，例如 `1.28.0-panel` → `v1.28.0` |
| 发布产物 | GitHub Releases + `checksums.txt` |
| 容器镜像 | `ghcr.io/renleihaokun/workbuddy2api-panel`，tag 由 workflow 生成 |
| 文档中的“当前版本” | 不再手工维护；查 Releases 或 `appVersion` |

## 变更复核门禁（强制）

改完代码不得直接推送 / 发版 / 部署。流程固定为：

1. 本地检查（`gofmt` / `go vet` / `go test` / 前端语法 / `check-docs`）；
2. 交给**本次改动的非作者**（subagent / teammate）只读复核 diff，按 P0/P1/P2 出结论；
3. P0/P1 修完并复测；
4. 复核通过后才允许 push、打 tag、建 Release、部署生产；
5. 重要迁移版本必须在 `appVersion`、tag / Release 说明、本文和部署记录中显式标注。

## 1.52.2-panel（聊天热路径零拷贝重构，根治多模态大请求内存放大）

- **版本**：`appVersion = "1.52.2-panel"`，目标 tag `v1.52.2`。
- **性质**：性能与稳定性补丁版本，**不是**重要迁移版本；不改 `maxChatBodyBytes`（保持 64 MiB）、API 契约、`config.json`、`auths/`、`data/` 或磁盘格式。
- **零拷贝热路径重构**：新增纯标准库 `internal/jsonraw` 零拷贝顶层 JSON 切分与单次精确预分配重装工具，改造 `internal/server`（`chatCompletions` / `channelAdapt`）、`internal/session`（`ExtractKey` / `ResolveConversationID` / `TurnKey`）、`internal/prompt`（`Rewrite` / `Append` / `SystemText` / `SystemAsUser`）与 `internal/upstream`（`PrepareBodyOptStats` / `InjectPromptCacheKey` / `SanitizeOutboundIdentityBody` / `ToolNameAllowlist` / `ensureConsoleSystem` / `ChatStreamContextObject`）。聊天转发全程只做一次顶层切分并在出站单次组装，未改动的多模态 `user`/`tool` 消息与工具定义保持零拷贝直通，不重复解码内联 base64 图片；15.26 MiB（26 图 + 40 工具）压测单请求分配由 352–460 MiB（23×–30×）降至 ~46.8 MiB（~3.1×），单请求耗时由 1.71–2.23 s 降至 114–124 ms。
- **读体防放大、断连短路与长流零钉死**：`readBodyLimited` 对已知超限 `Content-Length` 设 `Connection: close` 并零读入直返 413，对 `>1 MiB` 与 chunked 请求体改用定长分块读取（免疫伪造 `Content-Length` 预分配放大）；在读体前后、轮转循环与上游准备前补充 `ctx.Err()` 短路；进入 SSE 透传前释放入站请求体引用，出站改用 `releasableBytesBody`（不挂 `req.GetBody` 闭包，传输完成 `Close()` 即释放底层缓冲），长流期不再将 20–64 MiB 请求体钉死在堆上。
- **验证**：`gofmt`、`go vet ./...`、全相关 Go 包单测（含与旧 `map[string]any` 管线的等价断言、身份字段零泄露与防伪造回归）、`node --check`、`node scripts/check-docs.js`、独立非作者两轮只读复核 `PASS`（0 P0/0 P1/0 P2），以及 GitHub Actions `go test -race ./...` 与实机发布验收。
- **发布与回退**：复核通过后推送 `main`，由 auto-release 创建 tag `v1.52.2` / Release，并按单文件流程部署生产机；回退直接换回 `1.52.1-panel` 二进制并重启，无需回滚数据文件。

## 1.52.1-panel（修复模型页上游短代号厂商显示）

- **版本**：`appVersion = "1.52.1-panel"`，目标 tag `v1.52.1`。
- **性质**：前端展示补丁版本，**不是**重要迁移版本；不改 `/panel/api/*`、`config.json`、`auths/`、`data/` 或磁盘格式。
- **修复**：WorkBuddy 上游 `/v3/config` 返回的 `vendor` 为内部单字母代号（如 `"f"`），此前在模型列表副标题与详情抽屉直接原样渲染为 `f` 并污染搜索框。现新增 `mdVendorInfo()` / `mdVendorLabel()`：识别已知规范厂商名，过滤 ≤2 字符内部短代号并按模型 ID 前缀准确映射为可读厂商（`DeepSeek`、`Moonshot`、`Zhipu`、`MiniMax`、`Qwen`、`Tencent`、`OpenAI`、`Google`、`Anthropic`、`StepFun`、`Xiaomi`、`WorkBuddy` 等；未知模型留空不显示乱码），同时支持中英文厂商关键词检索。
- **验证**：`gofmt`、`go vet ./...`、`go test ./internal/panel ./cmd/server`、`node --check`、`node scripts/check-docs.js`、独立非作者只读复核与实机发布验收。
- **发布与回退**：复核通过后推送 `main`，由 auto-release 创建 tag `v1.52.1` / Release，并按单文件流程部署生产机；回退直接换回 `1.52.0-panel` 二进制并重启，无需回滚数据文件。

## 1.52.0-panel（模型与价格页重构、缓存优先比价与持久化可用性账本）

- **版本**：`appVersion = "1.52.0-panel"`，目标 tag `v1.52.0`。
- **性质**：观测体验与前端重构版本，**不是**重要迁移版本；不改 `config.json`、`auths/`、既有 `usage.json`/`state.json` 磁盘格式或鉴权行为。仅在 `data/` 目录新增可选只读观测账本 `data/model-availability.json`（`0600` 原子写），回滚旧版直接忽略即可，无需迁移数据。
- **持久化模型可用性账本**：新增 `internal/modelavail` 包与 `data/model-availability.json`，记录各域各模型的确定性状态（`ok` / `denied`[11158] / `missing`[11102] / `blocked`），首次启动自动从历史 `usage`、`reqlog` 归档与实时 `model_locks` 回填；忽略瞬态 6004/429/5xx 且不参与选号路由。`GET /panel/api/models` 与 `POST /panel/api/models/refresh` 新增 `availability` 快照；新增 `POST /panel/api/models/availability/clear` 清除指定模型的持久化拒答记录与负缓存（不触碰 6004/6000 限流冷却）。
- **缓存优先实测比价与跨域修复**：修复旧版选中 CN 基准时将 Global 模型隐式替换到限时免费同域基准导致相对倍率全 `—` 的问题；移除上游牌价比值与主表有效价（`Σcredit ÷ Σtoken`），主表与相对基准改为默认按**实测缓存命中价**对比，并支持一键切换 `缓存价 | 输出价 | 输入价`。
- **前端 v8 账本表 + 详情抽屉**：将模型与价格页重做为 4 格 KPI 条 + 紧凑筛选栏（支持状态筛选与一键「隐藏无权限」）+ 全宽 8 列账本表 + 右侧 740px 滑出详情抽屉（三档对比表、峰谷「现在」与 7×24 热力图、缓存优先走势图、重置状态入口）；移动端（≤1000px）自动转为 2×2 KPI + 紧凑卡片流 + 底部抽屉。
- **验证**：`gofmt`、`go vet ./...`、`go test ./...`、前端 `node --check` 与 `routes.test.mjs`、`contrast.mjs`、`shoot.mjs`（84/84 通过）、`node scripts/check-docs.js`、独立非作者只读复核与实机发布验收。
- **发布与回退**：复核通过后推送 `main`，由 auto-release 创建 tag `v1.52.0` / Release，并按单文件流程部署生产机。部署前备份 `auths/`、`data/`、`config.json`；若需回退，换回上一版 `1.51.0-panel` 二进制并重启即可，不需要回滚数据文件。

## 1.50.0-panel（面板 UI v8：账本 2.0）

- **版本**：`appVersion = "1.50.0-panel"`，目标 tag `v1.50.0`。
- **性质**：前端视觉与交互优化版本，**不是**重要迁移版本；不改 `/panel/api/*`、`config.json`、`auths/`、`data/`、磁盘格式或 `/panel/classic/` 回退入口。
- **视觉基础**：统一字号、等宽字体使用边界与组件规范；Global 域色从焦橙改为紫灰（`--realm-global`），避免与主操作和告警色冲突；新增 `button.soft` 取代行内实心橙按钮；统一 `.tag`、`.realm-tag` / `.grp-badge`、`.gstat`、`.vtabs` / `.seg` 分段控件与 `.state-block` 状态块；收口浅深色对比度（全部正文/语义色 ≥ 4.5:1）并清理 `legacy.css` 4 条未使用规则。
- **壳层与导航**：顶栏改为中文面包屑；「刷新余额」仅在总览与账号页可见；1001–1280px 侧栏收为 64px 图标栏（并修复底部状态点在图标栏下的边距与居中）；账号入口增加待处理角标；二级导航吸顶。
- **总览与账号池**：总览快捷动作并入 hero 右侧、补「运行状态」卡，告警支持直达已筛选账号池（`wb:acct-filter`），趋势图补双 Y 轴刻度、可读时间标签与全桶悬停提示，最近活动结构化为 6 列网格；账号池顶部压成单行 7 列 ledger strip、到期提醒与官方补偿默认折叠并记忆选择、工具栏收敛为单行 +「批量操作」菜单、行内状态列瘦身、账号名支持键盘打开详情抽屉；重做抽屉（sticky 顶底、限流/凭证/保号心跳分节、原地响应刷新），并修复抽屉内触发弹窗/确认框时的 `z-index` 层级、`inert`/`lock` 解锁与 `Esc` 冒泡问题。
- **观测、系统与基建**：用量页指标区对齐 ledger strip，请求表加展开指示，配置页新增左侧目录、实时搜索、`需重启` / `即时生效` 标签（补齐抖动窗口与账号顺序字段标签位置）、修改高亮与长说明折叠；新增 `scripts/panel-preview/` 合成数据预览夹具、84 视口截图自检和对比度脚本，详见 [docs/ui-v8/README.md](ui-v8/README.md)。
- **验证**：`gofmt`、`go test ./...`、`go vet ./...`、全量前端 JS `node --check`、`node --test internal/panel/web_tests/`、`contrast.mjs`、`shoot.mjs`（84/84 通过）、`node scripts/check-docs.js` 与抽屉确认框 CDP 层级验证；非作者独立复核。
- **发布与回退**：复核通过后推送 `main`，由 auto-release 创建 tag `v1.50.0` / Release，并按单文件流程部署生产机。部署前备份 `auths/`、`data/`、`config.json`；若需回退，换回上一版 `1.49.0-panel` 二进制并重启（或临时访问 `/panel/classic/`），不需要回滚数据文件。

## 1.49.0-panel（DeepSeek Fetch 兼容抓取端点）

- **版本**：`appVersion = "1.49.0-panel"`，目标 tag `v1.49.0`。
- **性质**：功能版本，**不是**重要迁移版本；不改 `config.json`、`auths/`、`data/` 或磁盘格式。
- **抓取端点**：新增 `POST /v1/tools/fetch` 与 `POST /v1/fetch`，调用上游 `POST {chatBase}/agenttool/v1/webfetch`，统一返回 `{"title","content"}`；复用账号池、在途租约、token 刷新、错误冷却与退避；默认 CN，CN 可重试失败耗尽后回退 Global，显式 `realm` / `model` 域前缀禁用回退。
- **契约与安全**：Bearer 鉴权、1 MiB 请求体上限；`url` 必填且为 1–8192 Unicode 字符、带 host 的 http/https 绝对地址、禁止用户名/密码；`prompt` / `max_length` / `timeout` / `format` / `model_name` 出现即 `400 unsupported_parameter`。上游请求体固定为 `{"url":...,"format":"markdown","prompt":"","timeout":20,"max_length":100000}`；请求头复用 `SearchHeaders`，仅 WebFetch 在 UID 非空时附带账号 `X-Wb-Uid`，不复制任何入站反代/客户端头并沿用 `GuardTransport` 零出站红线。单次上游调用 30s 总超时、4 MiB 响应上限。
- **错误语义**：`title` 缺失补空串；上游 `content` 缺失、非字符串、为空或响应超限时返回 `502 upstream_error`，不罚号、不轮转。上游业务码 `15021/15022` 映射 `502 upstream_error` 并保留原文，不罚号、不继续轮转同域账号；未显式选域时尝试另一域。超时立即止损返回 `504 upstream_timeout`，不罚号、不跨域轮转。
- **请求记录**：抓取请求进入请求记录与请求指标，模型列标为 `WorkBuddy抓取工具`；不进入 `usage.search`，不新增用量面板抓取卡片。`/v1/tools/search` 的 `need_content=true` 保持 `400 unsupported_parameter`。
- **验证**：`gofmt`、`go test ./...`、`go vet ./...`、前端语法与路由测试、`node scripts/check-docs.js`；多位非作者独立复核（含反代信息零出站专项）；linux-amd64 构建物版本串与 checksum。
- **发布与回退**：复核通过后推送 `main`，由 auto-release 创建 tag / Release，并按单文件流程部署生产机。部署前备份 `auths/`、`data/`、`config.json`；若需回退，替换上一版 `1.48.0-panel` 二进制并重启，不需要回滚数据文件。

## 1.48.0-panel（v7 默认入口切换）

- **版本**：`appVersion = "1.48.0-panel"`，目标 tag `v1.48.0`。
- **性质**：面板入口切换版本，**不是**重要迁移版本；不改 `/panel/api/*`、配置字段、鉴权行为、`auths/`、`data/` 或磁盘格式。
- **默认入口**：`/panel/` 输出 v7；`/panel/preview` 与 `/panel/preview/` 以 308 重定向到 `/panel/`；`/panel/classic/` 保留一个发布周期，供同二进制回退。
- **交互收口**：登录完成后按当前 hash 重新加载深链页面；`theme-init.js` 在 CSS 前恢复手动锁定主题；320–420px 的 KPI 保持两列，无数据图表缩短空白，账号池把次要批量动作收进「批量操作」菜单。
- **可访问性**：危险确认框默认聚焦「取消」，补充确认描述关联、菜单状态和移动端 44px 触控目标。
- **发布与回退**：复核通过后推送 `main`，由 auto-release 创建 tag/Release，并按单文件流程部署生产机。部署前备份 `auths/`、`data/`、`config.json`；若需回退，替换上一版二进制，或临时访问 `/panel/classic/`。
- **验证**：路由契约、深链登录恢复、主题首屏、320/390/768/1024/1180/1440 视口、浅/深色、键盘焦点、`node --check`、`node --test internal/panel/web_tests/*.test.mjs`、`go test ./...`、`go vet ./...`、`node scripts/check-docs.js`，以及 linux-amd64 构建物版本串与 checksum。

## 1.47.2-panel（账号池内部滚动表头修复）

- **版本**：`appVersion = "1.47.2-panel"`，tag `v1.47.2`。
- **性质**：bugfix 补丁版本，**不是**重要迁移版本；不改 `/panel/api/*`、配置、凭据或数据格式。
- **账号池**：紧凑表最后一列表头保持 sticky，正文操作列保持 static；滚动 Global / CN 卡片内部时，右侧操作列不再与 sticky 表头分离，也不会让行内容穿入表头区域。
- **深色控件**：修复全局 input 重置覆盖开关样式的问题；开关恢复 40×22 胶囊、选中焦橙底和可见滑块，标签使用高对比墨色；禁用按钮透明度从 .48 提升到 .65，避免深色下文字不可读。
- **验证**：1281/1400/1440/1920 内部滚动 fixture 检查表头与正文列几何对齐；`node --check`、`node --test`、`go test ./...`、`go vet ./...`、`node scripts/check-docs.js`。
- **发布**：继续 preview-first；`/panel/` 保持 classic，`/panel/preview/` 承接新版。

## 1.47.1-panel（账号池域色与右列布局修复）

- **版本**：`appVersion = "1.47.1-panel"`，tag `v1.47.1`。
- **性质**：bugfix 补丁版本，**不是**重要迁移版本；不改 `/panel/api/*`、`config.json`、`auths/`、`data/` 或磁盘格式。
- **账号池**：CN 使用蓝灰 `--realm-cn`，Global 使用焦橙 `--realm-global`；域色只用于身份，不复用 `ok / warn / bad` 状态色。模型列表、模型详情和积分构成同步使用同一组域色。
- **布局**：单域筛选在宽屏保持半栏密度，1280px 以下占满/堆叠；1281–1400px 调整操作列预算；紧凑账号表正文操作列取消 legacy sticky，仅表头保持 sticky 并对齐内部滚动内容；状态限流详情允许折行；移动端操作列改为整行 grid，390/320 不再与名称/状态重叠。
- **验证**：`node --check` 全部新 JS、`node --test internal/panel/web_tests/*.test.mjs`、`go test ./...`、`go vet ./...`、`node scripts/check-docs.js`；fixture 覆盖 1281/1400/1440/1024/390/320，桌面 `scrollWidth <= clientWidth`，移动端无横向溢出。
- **发布**：继续 preview-first；`/panel/` 保持 classic，`/panel/preview/` 承接新版，`/panel/classic/` 保留回退。

## 1.47.0-panel（面板 v7 编辑式数据账本）

- **版本**：`appVersion = "1.47.0-panel"`，tag `v1.47.0`。
- **性质**：前端重构版本，**不是**重要迁移版本；不改 `config.json`、`auths/`、`state.json`、`usage.json`、`credit-history.json` 的磁盘格式，也不改 `/panel/api/*` 契约。
- **面板**：9 个入口重组为总览 / 账号 / 观测 / 系统四个工作区；默认进入 `#overview`；旧 hash 全部兼容。账号池改为 CN / Global 双栏主列 + 行详情抽屉，使用原生表单控件。
- **视觉**：编辑式数据账本，暖纸 / 墨黑 / 焦橙、IBM Plex Sans + Mono、自托管字体、无玻璃拟态与渐变按钮；严格 CSP 新增 `font-src 'self'`。
- **资源**：新前端位于 `internal/panel/web/`，零构建原生 ES Modules；`core / components / pages / charts` 分层，CSS 使用 cascade layers 拆成 `legacy / tokens / base / layout / components / pages / responsive`；`ui.js` 承接移动端字段标签、抽屉焦点和图表可读性；静态资源继续 `go:embed` + ETag + no-cache。
- **发布与回退**：发布时 `/panel/preview/` 先承接新版，`/panel/` 继续 classic；验收后把 `newPanelDefault` 改为 `true` 再发一次，`/panel/classic/` 保留旧面板一个发布周期。发布前备份 `auths/`、`data/`、`config.json`，按单文件流程部署；回滚切回上一版二进制即可，不需要回滚数据文件。
- **验证**：`node --check internal/panel/web/assets/js/*.js`、`go test ./internal/panel`、`go test ./...`、`go vet ./...`、`node scripts/check-docs.js`；并在 1440 / 1024 / 768 / 390 / 320 视口检查浅深色、无横向溢出、键盘焦点和行详情抽屉。

## 1.46.0-panel（三协议搜索 / 统一错误契约 / 搜索用量面板）

- **版本**：`appVersion = "1.46.0-panel"`，tag `v1.46.0`。
- **性质**：功能版本，**不是**重要迁移版本；不改 `config.json`、`auths/`、`state.json`、`usage.json`、`credit-history.json` 的磁盘格式，正常执行单文件替换即可。
- **搜索协议**：新增 `POST /v1/search`（上游原文结构）与 `POST /v1/tools/search`（DeepSeek Search 兼容形状），并增强 `POST /v1/search/messages` 的 Anthropic `x-api-key` 鉴权；三个入口共享账号池、租约、token 刷新与冷却。默认 CN，CN 可重试失败后回退 Global；显式 `realm` / `model` 域前缀禁用回退；上游明确 `upstream_busy` / `model_busy` 时 fail-fast，不跨域放大请求。上游未实现的过滤参数和非空 `ori_question` / `localization` 明确返回 `400 unsupported_parameter`，不再静默忽略。
- **错误语义**：OpenAI / Anthropic / DeepSeek 错误信封统一，增加 `X-Request-Id`、Anthropic `request_id`、稳定 `code` / `param` / `gateway_hint` / `Retry-After`。模型级 `6004/6000` 全池限流返回 `429 rate_limit_exceeded`；`11102/11158` 返回 `400 model_unavailable`；混合锁按可重试的 `429` 处理。2xx 但 `code != 0` 的普通业务错误不再进入账号轮转。部分客户端可见状态会从旧的笼统 `503` 收敛为 `400` / `429` / `502`，调用方应以 HTTP 状态码与稳定 `code` 为准。客户端主动取消搜索不罚号。
- **搜索用量**：按认证通过的客户端请求计数，重试不重复计数；进入总量、域、账号、API Key 与时序，不进入模型 token、模型明细或积分统计。面板用量页新增独立“联网搜索”区块。
- **部署门禁**：`deploy-wb2api.sh` 在 `DRY_RUN=1` 时也检查 `config.json`、服务 / manager / `DefaultEnvironment` / `EnvironmentFile` 中的代理与透传开关；正式部署必须提供 `VERIFY_KEY`，并校验无 key `/status` 为 `401`、正确 key 为 `200`，否则回滚且不写 `SUCCESS`。
- **升级步骤**：① 备份 `auths/`、`data/`、`config.json`；② 按 [deployment.md](deployment.md) 先干跑并确认 `DRY_RUN_OK`；③ 使用 `VERIFY_KEY` 正式执行；④ 校验 `deploy-last-status`、`/healthz` 的 `X-Service` / `X-Version=1.46.0-panel` 与 `/status` 鉴权烟测。
- **回滚**：切回 `v1.45.0` 二进制并重启；本次不改磁盘格式，回滚不需要自动覆盖 `auths/`、`data/`、`config.json`。回滚前仍保持 `passthrough_ip=false` 与 `env_proxy=false`，避免旧二进制重新启用透传。

## 1.45.0-panel（反代信息零出站 / 凭据合并写 / 状态写入重试）

- **版本**：`appVersion = "1.45.0-panel"`，tag `v1.45.0`。
- **性质**：**重要迁移版本**。不改 auth/state/usage 磁盘格式，但改变出站安全边界、auth 合并写行为和环境代理默认值。
- **反代信息零出站**：所有上游 HTTP client 经过 `internal/outbound.GuardTransport`，统一删除 `Forwarded`、`X-Forwarded-*`、`X-Real-IP`、`X-Client-IP`、`Via`、`Proxy-Connection` 等头；客户端 IP 只进本地日志。入站 `X-Trace-ID` / `X-Conversation-*` 只作为派生输入，上游收到网关生成/加盐值；chat body 中的 `conversation_id`、`metadata`、客户端 `user_id` / trace / `prompt_cache_key` 同样清理或加盐派生。带凭证客户端只允许同源/官方域名 HTTPS 重定向。
- **登录与凭据写回**：`login.sh` 不再用 Python 直写 `O_TRUNC`，统一走 `cmd/login save` 的合并锁写；auth 写回增加文件摘要 CAS、跨进程 refresh 锁和 `.pending` 写前日志，旧实例/已删除账号的迟到写入会被拒绝，崩溃后可在摘要匹配时恢复新 refresh token。
- **配置迁移**：`upstream.passthrough_ip` 已废弃并强制 `false`，即使旧配置写成 `true` 也不会透传；`upstream.env_proxy` 默认 `false`，只有可信正向代理才可显式开启。部署前检查并清理 `HTTP_PROXY` / `HTTPS_PROXY` / `WB2A_PASSTHROUGH_IP`。
- **凭据与状态**：`SaveAtomic` 与重登路径统一合并写，保留 `device_token` / `proxy` / `weight` / 未知键；auth 文件坏 JSON 拒绝覆盖；usage/pool/panelauth/apikeys 写失败保留 dirty 并重试；Redis 写改为 per-key 最新值 worker，避免旧写覆盖新值。
- **升级步骤**：① 备份 `auths/`、`data/`、`config.json`；② 将配置文件中的 `upstream.passthrough_ip` 写成 `false`；③ 确认 `upstream.env_proxy=false` 或使用可信正向代理；④ 单文件替换二进制并重启；⑤ `curl -D - http://127.0.0.1:7863/healthz` 校验 `X-Service: workbuddy2api` 和 `X-Version: 1.45.0-panel`。
- **回滚**：换回 `v1.44.0` 二进制并重启；回滚前保持 `passthrough_ip=false`，否则旧二进制可能重新启用透传。若 auth 文件异常，使用部署前 `auths/` 备份恢复。

## 1.44.0-panel（运行日志筛选分页 / 账号池与用量明细规模化 / 长窗日聚合）

- **版本**：`appVersion = "1.44.0-panel"`，tag `v1.44.0`。
- **性质**：功能版本，**不是**重要迁移版本；不改 `config.json`、`auths/`、`state.json`、`usage.json`、`credit-history.json` 的磁盘格式，不改鉴权模型；新增查询参数与响应字段均为向后兼容的增量。
- **运行日志**：请求记录支持服务端 `q` / 域 / 密钥 / 结果 / 模型不一致 / 时间范围筛选与 `offset` 分页，返回 `total` / `has_more`，行内可展开 Request ID、来源 IP、UA、Token、缓存、路由标记等取证详情；服务日志支持任务 / 对话 / 系统频道、关键词与 `warn/err` 级别过滤，三频道各自独立保留最近 500 行；积分历史支持账号/UID 搜索、收支方向筛选与分页。
- **账号池与用量明细**：账号池增加搜索、状态筛选、异常/积分/用量/最近成功排序、每栏分页、紧凑行高与自动刷新暂停；用量明细与积分扣除明细增加搜索、域筛选、表头排序与分页；长窗口（>72h 或超过 96 个小时点）由服务端按日聚合，前端图表同步支持日点。
- **交互与移动端**：自定义下拉在选项较多时可搜索；跨断点重绘只重画当前激活图表；配置页有未保存修改时，导航、跨视图跳转和浏览器前进/后退都会要求确认。
- **升级 / 回滚**：正常单文件替换二进制；旧配置与数据无需迁移。回滚用上一版二进制（`wb2api.bak-*` 或 `v1.43.1` Release）并重启即可。
- **验证**：`GET /healthz` 返回 200；未鉴权 `/panel/api/overview` 与 `/v1/models` 返回 401；打开运行日志确认三个子页签、筛选与分页；`GET /panel/api/request_logs?limit=50&offset=0` 含 `total` / `has_more`；用量页长窗口请求含 `series_granularity=auto` 并返回日点。

## 1.43.1-panel（修复面板保存配置时 quiet_hours 被误序列化为数组）

- **版本**：`appVersion = 1.43.1-panel`，tag `v1.43.1`。
- **性质**：bugfix 补丁版本，**不是**重要迁移版本；不改 `config.json`、`auths/`、`state.json`、`usage.json` 格式或网关路由。
- **修复**：`internal/panel/app.js` 的 `collectConfig()` 原先使用 `name.endsWith('_hours')` 泛匹配整点数组，导致非空字符串 `schedule.quiet_hours`（如 `"00:00-08:00"`）被拆成 `[NaN]`，引发保存配置报 `cannot unmarshal array into Go struct field Config.schedule.quiet_hours of type string`。现改为显式白名单 `HOUR_LIST_CFG`，并新增 `TestAppJSCollectConfigQuietHoursString` 回归测试。
- **升级 / 回滚**：正常单文件替换二进制；回滚换回 `wb2api.bak-*` 或 `v1.43.0` 并重启。

## 1.43.0-panel（保号防风控降噪：夜间静默窗 / 401 短路熔断退避 / 终态死号跳过 / 目录保活降频）

- **版本**：`appVersion = 1.43.0-panel`，tag `v1.43.0`。
- **性质**：防风控降噪功能版本，**不是**重要迁移版本；不改 `config.json`、`auths/`、`state.json`、`usage.json` 的既有磁盘格式、API 路由、鉴权行为，也不影响 `pool.cross_domain_model_fallback` 全天工作。
- **防护与降噪**：
  - **终态死号免疫 & 暂停号保留保号**：`schedule.include_disabled_in_tasks=true` 时仅覆盖手动禁用（`manual`）与未分型禁用账号，`session_dead` / `banned` 终态账号一律跳过不打上游；`paused`（暂停选号）账号仍参与签到、活跃上报、猫猫旅行、连登管家、保活、余额刷新与补领清扫，且永不接入 chat 选号。
  - **高频轮询夜间静默窗（`schedule.quiet_hours`）**：新增三态配置项（默认 `"00:00-08:00"`，填 `""` 或 `"off"` 关闭，热生效），仅暂停 `balance_refresh` 与 `task_sweep`，窗口结束时附加 `0–5m` 随机唤醒偏移；不影响整点签到 / 保活 / 成长队列与面板手动触发。
  - **默认周期降频与抖动**：`balance_refresh_minutes` 与 `task_sweep_minutes` 默认均调至 `60` 分钟，运行期叠加 `±20%` 周期抖动。
  - **单号 401 短路与同轮熔断退避**：签到 / 余额 / 补签 / 礼包 / 补偿 / 连登 / 抽奖 / 旅行 / 任务中心扫描 / 补领清扫命中 HTTP 401 或 `12153` 立即跳过该账号剩余端点；定时轮次（含跨抖动分钟的同小时槽位）累计 `≥ 3` 个账号返回 401 提前中止剩余账号，并对 `balance_refresh` / `task_sweep` 触发指数退避（基础间隔 `<1h` 从 `1h` 起跳、`≥1h` 按 2 倍递增至 `2h → 4h → 6h`，上限 `max(6h, base)`），干净轮次自动清零。
  - **模型目录保活降频**：`catalogTTL` 延至 `6h`，后台刷新周期延至 `3h`（`±15%` 抖动，cooldown `2h`），并在 `batch_dead_gate` 触发期间自动跳过探测。
- **升级 / 回滚**：正常单文件替换二进制；旧版 `config.json` 未显式写 `schedule.quiet_hours` 时自动按默认 `"00:00-08:00"` 生效，若老配置设了 `task_sweep_minutes: 15` 或 `include_disabled_in_tasks: true` 可按需改为 `60` / `false`。回滚用上一版二进制（`wb2api.bak-*` 或 `v1.42.0` Release）并重启即可，无需迁移数据。
- **验证**：`GET /healthz` 返回 `200`、未鉴权 `/panel/api/overview` 与 `/v1/models` 返回 `401`、启动日志确认 `quiet_hours=00:00-08:00` 与 `balance_refresh` / `task_sweep` 周期及退避配置。

## 重要迁移版本：1.42.0-panel（移除内置 Responses API 兼容层 + 面板视觉重塑）

- **版本**：`appVersion = 1.42.0-panel`，tag `v1.42.0`。
- **性质**：**重要迁移版本**。`POST /v1/responses` 从 200 变为 **404**（破坏兼容）；其余端点、`config.json`、`auths/`、`state.json`、`usage.json` 的磁盘格式与鉴权行为全部不变。
- **为什么移除**：协议转换不是反代面板的职责，应由用户自己的网关（new-api / gpt-load 等）在前面完成 responses→chat 改写，再打到本网关的 `/v1/chat/completions`；且要真正接入 Codex 远不止一个 wire 协议的事（工具语义差异、推理摘要 / encrypted_content、`store` 会话存储、内置工具执行等每一项都要单独对齐）。
- **移除内容**：`internal/responses/` 整包、`internal/server/responses.go`（入站改写 + 出站翻译垫片）及其测试。
- **行为不变**：`/v1/chat/completions` 出站请求逐字节不变（选号、轮转、冷却、提示词改写、指纹脱敏、原生工具调用标记还原、用量账本、请求头族与 UA 全部照旧）。对「客户端经外部协议转换网关接入」的适配能力全部保留（出站剥离 `reasoning_text`、`image_url` 形态归一、`developer`→`system`、Codex instructions 指纹改写、DSML 标记还原）。
- **历史归档口径**：`reqlog` 的 `AggregateResponsesPath` / `isUpstreamPath` **保留为只读历史路径**——归档留存期（`logging.request_retention_days`，默认 **7 天**）或归档体积上限（`logging.request_archive_max_mb`，默认 **100 MiB**）先到者之前，仍有旧的 `/v1/responses` 事件，删掉会让历史窗口的 total / 上游标注率 / 不一致率静默变小、与旧报告不可比。`handler.tracedRequest` 已摘掉该路径，404 不再记账，**不会**污染 `Upstreams["unknown"]` 分母。两者都过期后自然归零，届时才可清理该常量与 `scripts/tps-report.py` 的 `UPSTREAM_PATHS`（清理时需同步改 README / `docs/operations.md` / `app.js` 的「（+ 历史 responses）」文案）。
- **移除内容**：`internal/responses/` 整包、`internal/server/responses.go`（入站改写 + 出站翻译垫片）及其测试；`internal/server/bodylimit_test.go` 里原 `TestResponsesBodyLimitRejectsOversize`（断言 413）改为 `TestResponsesEndpointGone`（断言 404）。
- **升级步骤**：
  1. 备份 `auths/`、`data/`、`config.json`；
  2. 单文件替换二进制并重启；
  3. 仍在用 `wire_api = "responses"` 直连本网关的客户端会全部 404 —— 必须在前面架协议转换网关，baseURL 指向 `/v1/chat/completions`；或改用支持 chat wire 的客户端。
- **回滚**：换回上一版二进制（`wb2api.bak-*` 或 v1.41.0 Release）并重启即可，无数据迁移；回滚后 `/v1/responses` 恢复。
- **验证命令**：
  ```bash
  curl -s -o /dev/null -w '%{http_code}\n' -X POST http://127.0.0.1:7863/v1/responses   # 期望 404
  curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:7863/healthz               # 期望 200（账号池可服务时；无 healthy 账号则 503）
  ```
  另需确认：`/v1/chat/completions` 正常出流；面板「通道健康 → 上游标注率」的**分母不因旧客户端 404 而变化**（这条最容易被忽略）。
- **发布后动作（必须）**：CI 自动生成的 Release body 只有通用文案，**不会**自动带「重要迁移版本」字样。tag `v1.42.0` 打上、Release 建好后，必须用 `gh release edit v1.42.0` 把本节的升级 / 回滚 / 验证摘要补进 Release 说明（与 1.38.0 同一条门禁）。
- **面板视觉重塑**（同版本，不涉及行为变更）：设计令牌（色板 / 字号 / 间距 / 阴影 / 图表色）重做，KPI 卡语义色从顶部 2px 细线改为左侧 3px 导轨，导航选中态改实底，账号表修「已暂停选号」折行 / uid 折行 / 状态列过窄，图表网格线与轴刻度加强。`internal/panel/*_test.go` **零改动**（未放宽任何契约）；`surface/bg` 对比度余量深色 1.135→1.244、浅色 1.142→1.302。
- **门禁加固**：`scripts/check-docs.js` 新增「`internal/responses` 不得复活」负向断言与 **Markdown 锚点校验**（原来只校验文件存在、不校验锚点，删章节留下的死链 CI 抓不到）。

## 1.41.0-panel（账号池双栏 / 用量分域 / 积分构成主从 / 模型基准倍率）

- **版本**：`appVersion = 1.41.0-panel`，tag `v1.41.0`。
- **性质**：功能版本，**不是**重要迁移版本；不改 `config.json`、`auths/`、`state.json`、`usage.json` 的既有磁盘格式与鉴权行为。
- **前端**：
  - 账号池 CN / Global 双栏分屏（≤1280 堆叠），紧凑 5 数据列 + 单主操作 / `⋯` 菜单，手机卡片化；
  - 用量页模型维度按 `by_model_realm` 拆 CN / Global 行，已省与积分扣除的模型行带域徽标；
  - 积分构成改为主从布局，区分「基线未拉取 / 已扫描 0 个包 / 查询失败」，刷新失败保留上一份明细；
  - 模型与价格默认按当前时间范围请求数排序，新增基准定价模型（默认 `deepseek-v4.1-flash`）与「基准 ×N」相对倍率，详情同时给牌价比值与实测有效价比值。
- **API 兼容**：`/panel/api/usage` 新增 `by_model_realm`、`credit_by_model[].realm`；`/panel/api/packages` 新增顶层与行级 `baseline`。均为新增字段，旧版前端 / 旧二进制可忽略；`usage.json` 桶格式未变。
- **升级 / 回滚**：正常单文件替换；回滚用上一版二进制（`wb2api.bak-*` 或 v1.40.0 Release）。新增 JSON 字段可被旧版忽略，无需迁移数据。
- **验证**：面板「账号池」双栏、用量按模型 CN / Global 两行、积分构成三种空态、模型页基准选择与相对倍率；`/healthz` 正常。

## 重要迁移版本：1.40.0-panel（持久化会话 + 多 API 密钥与后台心跳观测）

- **版本**：`appVersion = 1.40.0-panel`，tag `v1.40.0`。
- **性质**：**重要迁移版本**。控制台会话与网关多 API 密钥均引入持久化存储与数据口径升级（注：版本号跳过已废弃的只读探活分支，直接从 `1.38.1-panel` 跨到 `1.40.0-panel`）。
- **新增持久化文件**（均落于 `state_file` 同级 `data/` 目录，`0600` 原子写入，只存 SHA-256 摘要）：
  - `data/panel-sessions.json`：持久化控制台登录会话摘要，默认 `session_ttl = 720h`（30 天）、`session_idle = 0`（不启用空闲超时）、Cookie `SameSite=Lax`；进程重启后有效登录态不丢失，在「控制台安全」只改会话时长时不再踢出当前会话；
  - `data/api-keys.json`：托管多 API 密钥仓库（`wb-...` 新建仅显示一次），支持与顶层 `api_key` / `WB2A_API_KEY` 兼容并存、在「API 密钥」页按需清空顶层 `api_key`；托管密钥全部禁用时网关依然 **fail-closed（回 401）**，任何网关密钥均不能进 `/panel/api/*`。
- **账本与状态兼容**：`data/usage.json` 新增 `key_buckets` 顶层字段（保留原有 `Buckets` 结构不变）并按密钥归因 `reqlog`/`usage`；`data/state.json` 为账号新增可选后台心跳字段（`last_checkin_at/status`、`last_balance_at`、`last_keepalive_at/status`、`last_task_at/summary`），均带 `omitempty`。如需回滚至 `1.38.1-panel`，回滚前先备份 `data/`，旧版二进制会忽略未知顶层/可选字段，但已写进 `data/api-keys.json` 的新密钥不会生效（需确保 `config.json` 保留兜底 `api_key`）。

## 重要迁移版本：1.38.0-panel（控制台凭据解耦）

- **版本**：`appVersion = 1.38.0-panel`，tag `v1.38.0`。
- **性质**：**重要迁移版本**。控制台从“复用网关 api_key”切到“独立密码 + HttpOnly 会话 Cookie”；`password` 模式下 `api_key` 不再能进控制台，`GET /panel/api/config` 不再回显 `api_key` / `password_hash`。
- **兼容**：旧配置没有 `panel.auth` 且 `api_key` 非空时按 `legacy_api_key` 启动，升级后仍可用原 `api_key` 登录一次；`api_key` 为空时实际是 `none`（控制台开放，只适合隔离环境）。在面板「控制台安全」设置独立密码后自动切到 `password`。
- **升级步骤**：备份 `config.json` / `auths/` / `data/` → 部署 → 用原 `api_key` 登录 → 设置控制台密码 → 用新密码重新登录 → 验证 `api_key` 访问 `/panel/api/*` 为 401、`/v1/*` 仍 200。
- **回滚**：恢复上一版二进制 + 配置备份；或把 `panel.auth.mode` 改回 `legacy_api_key` 并重启（前提 `api_key` 非空；为空则同时设置 `api_key`，或改用 `none`）。旧二进制会忽略 `panel.auth`。
- **验证**：`GET /panel/api/auth/state` 应从 `mode=legacy_api_key, password_set=false` 变为 `mode=password, password_set=true`。
- **环境变量**：`panel.auth.*` 只从 `config.json` 读，不支持 env（避免面板保存与 env 覆盖互相打架）；`WB2A_API_KEY` 仍是运行期最高优先级，面板保存后会重新套用，不会把网关意外变成无鉴权。**1.37.x 曾支持 `WB2A_PANEL_AUTH_MODE` / `WB2A_PANEL_PASSWORD_HASH`，1.38.0 已移除，请改到 `config.json`。**
- **Docker 反代**：跨容器 nginx 的 `RemoteAddr` 不是回环，`X-Real-IP` / `X-Forwarded-Proto` 不会被信任；需 host 网络或显式 `panel.auth.cookie_secure=true`，并让反代传真实 `X-Real-IP`。
- **Release 说明**：CI 自动生成的 Release body 不会自动带“重要迁移版本”字样；发布后必须用 `gh release edit` 补上本节的升级/回滚/验证摘要。

## 正常发版流程

1. 修改 `cmd/server/main.go` 的 `appVersion`；
2. 跑本地检查（见 [development.md](development.md)）；
3. 提交并推送到 `main`；
4. `.github/workflows/auto-release.yml` 检测 `cmd/server/main.go` 改动，读取版本号；
5. tag 不存在则创建并推送；
6. 显式 dispatch `go-binaries.yml` 与 `docker-ghcr.yml`；
7. 检查 Release 资产与 Actions 结果。

自动流程的幂等边界：tag 已存在时跳过，不会覆盖已发布资产。补发 / 演练可手动 dispatch workflow 到目标 tag 引用。

## CI 断言

`go-binaries` 会检查：

- `go test -race ./...`；
- tag 名等于 `appVersion` 去掉 `-panel`（`-ci` 演练 tag 豁免）；
- 二进制内确实包含 `appVersion` 字符串；
- 打包命名不带 `-panel` 后缀。

发布前本地至少确认：

```bash
go vet ./...
go test ./...
node scripts/check-docs.js
bash -n deploy-wb2api.sh
```

## 2026-12 控制台鉴权迁移注意（1.37.0 起代码已含，1.38.0 起补齐门禁与标注）

- 旧配置没有 `panel.auth` 且 `api_key` 非空时仍按 `legacy_api_key` 运行：发布后可以继续用原 `api_key` 登录控制台；`api_key` 为空时实际是 `none`（控制台开放）。
- 在面板「控制台安全」设置独立密码后，配置写成 `panel.auth.mode=password`；此后 `api_key` 只用于 `/v1/*` 与 `/status`，不能再进控制台。
- `GET /panel/api/config` 不再返回 `api_key` / `panel.auth.password_hash`；依赖该字段的脚本需要改为读配置文件或使用专门的密钥轮换入口。
- 回滚：旧二进制会忽略 `panel.auth` 块，继续用 `api_key`；新二进制可把 `mode` 改回 `legacy_api_key`。两种情况都先备份 `config.json`。
- 发布二进制改为 Go 1.27.4 构建；`go.mod` 的 `go` 指令同时提升，不要只改编译器。

## Windows 杀软误报

Release 的 Windows 包用 Go 静态编译并 `-ldflags "-s -w"` 去符号，Windows Defender 等引擎可能把它启发式判成 `HEUR:VirTool/Obfuscator.a` 并直接删除。这是**误报**，不是项目被感染：

- 以 Release 的 `checksums.txt` 校验 SHA-256，不要从第三方转存下载；
- 需要在本机运行时，把解压目录加入杀软排除项，或先在不常驻实时防护的目录里校验；
- 发布说明里提前写明误报特征，减少用户恐慌；若误报严重，再评估去掉 `-s -w`（体积变大）或代码签名。

## 产物

| 渠道 | 内容 |
|---|---|
| GitHub Release | Windows amd64 zip；Linux amd64 / arm64 tar.gz；macOS amd64 / arm64 tar.gz；`checksums.txt` |
| GHCR | 多架构镜像 `linux/amd64`、`linux/arm64`；tag 含版本、主次版本、sha 等 |

Release 资产含二进制、`config.example.json`、README 与 `deploy-wb2api.sh`；不含 `auths/`、`data/`。生产部署脚本既可从 Release 包取，也可从源码仓库同步到服务器——**从 Windows 工作区 scp 时要先确认是 LF**（`core.autocrlf` 会把它变成 CRLF，`set -Eeuo pipefail\r` 会让脚本直接失败），上传后先 `bash -n`。

## 回滚

- Git tag 回退不能覆盖已发布资产；回滚以部署上一版本二进制 / 镜像为准。
- 单文件部署使用 `deploy-wb2api.sh`；发布前先执行带安全门禁的 `DRY_RUN=1` 校验，正式部署必须提供 `VERIFY_KEY`。
- 生产回滚步骤与备份边界见 [deployment.md](deployment.md) 与 [operations.md](operations.md)。

## 版本记录

### 1.40.0（2026-12-08）

- **控制台持久化会话与长效策略**（`internal/panelauth`、`cmd/server`、`internal/panel`）：
  - 新增 `NewPersistentSessionStore`，将控制台会话 SHA-256 摘要以 `0600` 原子写入 `data/panel-sessions.json`（与 `state_file` 同目录），启动自动恢复并剔除过期摘要、进程退出主动 `FlushSessions()`；
  - 默认 `session_ttl` 由 `12h` 改为 `720h`（30 天），`session_idle` 由 `30m` 改为 `0`（不启用空闲超时；`>=0` 合法），Cookie 切为 `SameSite=Lax`；
  - `#secForm` 新增持久化会话有效期/空闲超时选择器，`POST /panel/api/auth/password` 仅改策略且未改密码时保留当前登录会话。
- **网关多 API 密钥管理与控制台完全隔离**（`internal/apikeys`、`internal/server`、`internal/panel`、`internal/reqlog`、`internal/usage`）：
  - 新增 `internal/apikeys`（`data/api-keys.json`，`0600` 只存 SHA-256 摘要 + 前缀，新建仅返回一次完整 `wb-...` 明文）；网关 `/v1/*` 与 `/status` 同时校验托管多密钥与尚未清空时的顶层 `api_key`/`WB2A_API_KEY`，存在托管密钥时即使全部禁用也 **fail-closed** 返回 401；
  - 面板新增独立「**API 密钥**」视图（`#view-keys`）与 `/panel/api/keys*`、`clear_legacy` 接口，并从 `#cfgForm` 移除 `#cfgKey`；增加 `EnvAPIKeyOverride` 只读感知；
  - `reqlog` 新增 `key_id` / `key_name` 与 `?key=` 过滤；`usage` 升级到 `fileVersion = 5`，在独立顶层 `key_buckets` 累计按密钥用量（保持既有 `Buckets` 不变，保证 `1.38.1` 回滚兼容），面板用量明细新增「**按密钥**」维度。
- **暂停选号账号的后台保号心跳与 `batch_dead_gate` 告警横幅**（`internal/pool`、`internal/scheduler`、`internal/panel`）：
  - `Entry`/`AccountStatus`/`state.json` 新增 `last_checkin_at/status`、`last_balance_at`、`last_keepalive_at/status`、`last_task_at/summary`，由 `scheduler`（签到/保活/活跃上报/猫猫旅行）与 `panel`（手动签到/手动刷新/补领清扫/成长任务队列）统一记录；
  - 账号表「状态」列（含 1001–1400px 窄屏）对暂停账号展示「保号」紧凑心跳摘要，悬停与「最近成功」列给出全部四类任务时间戳与结果；
  - 账号池页顶部新增 `#batchGateBanner`：当 `d.batch_dead_gate.tripped` 为真时显著提醒并支持确认后一键调用 `POST /panel/api/pool/resume-gate` 恢复后台调度。
- **文档同步与版本号**：跳过已废弃分支直接发布 `1.40.0-panel`，修复 `README.md` Go 版本徽标 / 任务并发描述 / 视角清单，补齐 `1.37.0`–`1.38.0` 版本记录，同步 `docs/*` 与 `scripts/check-docs.js`。

### 1.38.1（2026-12-08）

- **CN 登录站点切回 `www.workbuddy.cn`**（`internal/loginsite`）：`copilot.tencent.com/login` 已会 `302` 重定向至 `www.codebuddy.cn`；将 `siteCN.API` 切换为 `https://www.workbuddy.cn`，使 CN 授权链路（`auth/state`、`auth/token`、`login/account` 与授权页）原生留在 `www.workbuddy.cn`。
- **模型目录周期保活与跨域回退修复**（`internal/upstream/catalog.go`、`cmd/server/main.go`、`internal/server/handler.go`）：`catalogTTL` 调整为 `2h` 并新增 45m 周期刷新循环 `startModelCatalogRefresh`（CN 走 `RefreshCNModels`，global 走 `RefreshGlobalModelInfos` 以绕过 1h 内存缓存早退并刷新 `storeCatalogNames` 时间戳），避免整夜无 `/v1/models` 流量后跨域模型回退因快照过期误报 `400 model_unavailable`；跨切失败改按 `pickRealm` 归因 `ModelBlockedForRealm`。
- **面板密码表单与配置表单解耦**（`internal/panel/index.html`、`internal/panel/app.js`）：将「控制台安全」移出 `#cfgForm` 放入独立 `#secForm`，`#cfgKey` 改用 `autocomplete="new-password"`，并为 `user_agent` / `client_version` / `cli_version` / `listen` / `prompt_file` 补齐 `autocomplete="off"`，防止改密或登录保存时浏览器误将网址回填到 `upstream.user_agent`。

### 1.38.0（2026-12-07）

- **控制台凭据与网关 `api_key` 正式解耦**（重要迁移版本）：`panel.auth.mode=password` 下要求独立控制台密码（PBKDF2 600k 迭代）与 HttpOnly 会话 Cookie + CSRF 防护，`api_key` 不再被 `/panel/api/*` 接受；`GET /panel/api/config` 脱敏不再返回 `api_key` / `password_hash`。
- 移除 `1.37.x` 遗留的 `WB2A_PANEL_AUTH_MODE` / `WB2A_PANEL_PASSWORD_HASH` 环境变量支持，统一从 `config.json` 读写并保留 `WB2A_API_KEY` 顶层运行期覆盖；补齐安全文档 `docs/security-2026-12-crypto.md` 与 `check-docs` 校验门禁。

### 1.37.0 / 1.37.1（2026-12-07）

- **密码学与控制台登录基础设施上线**：引入 `internal/httpauth` 常量时间摘要校验、`internal/panelauth` 会话存储与按 IP 登录失败限流，新增 `-hash-password` CLI 与浏览器登录页 / CSRF / 安全响应头；Go 工具链与 `go.mod` 升级至 `1.27.4`（确保默认启用 `X25519MLKEM768` 后量子 TLS）。
- 新增 `-tls-probe` 诊断入口与 `scripts/check-docs.js` 文档/敏感信息防泄漏门禁脚本。

### 1.36.0（2026-12-05）

- 官方 API 牌价（面板「已省」折算）补 5 条并全表复核：新增 GLM-5.4（8 / 28 / 2）、
  MiniMax-M4（5 / 20 / 0.30）、混元 Hy4 flash（0.5 / 2 / 0.02，`hy4flash-free`）、
  DeepSeek `deepseek-flash` 与 `deepseek-v4.1-flash-sg`（均按 V4.1-Flash 高峰价
  2 / 8 / 0.04 折）；存量 19 条经 2026-12-05 复核未调价。
- 生产 `data/usage.json` 里已在用的 `glm-5.4` / `minimax-m4` / `deepseek-v4.1-flash-sg` /
  `hy4flash-free` 不再落「未定价」，覆盖率缺口随之缩小；Hy4 当前 5 折促销只在 note
  里注明，金额仍按刊例价折（促销期内偏高约 2 倍）。
- 测试：锁死 24 条种子与示例逐条一致（键 / 三档 / 峰谷），示例峰谷不再只校验单条；
  `TestSnapshotPricingPeakHours` 改为显式北京时间工作日 10 点 / 13 点，断言 13.5 元。
- 发版前经两位独立子代理复核（牌价数据准确性 / 代码与发版就绪度），修复别名 note、
  示例注释与峰谷测试口径问题。

### 1.35.0（2026-12-04）

- **登录身份与运行时身份同源对齐**（`internal/loginsite`）：抽离官方站点域表、默认客户端版本（CN `5.11.3` / GL `5.11.7`，内置 CLI 统一 `2.176.0`）、分端点出站头族（`HeadersForState` / `HeadersForToken` / `HeadersForAccount`）与业务码表，供面板（`internal/panel/login.go`）与 CLI（`cmd/login`）共同消费。
- 移除登录链路遗留的 `CLI/2.63.2 CodeBuddy/2.63.2`、`platform=CLI` 与 `Origin: https://www.codebuddy.cn`，改为 WorkBuddy Desktop 口径（CN `platform=workbuddy`、`X-Domain: www.workbuddy.cn`；GL `platform=workbuddy-ai`），不再对设备码 JSON 请求发送 `Origin`/`Referer`/`X-Requested-With`，授权链接自动补充 `version` 与（CN）`loginSessionId`。
- **运行时覆盖联动与无竞态热更**：面板修改 `upstream.user_agent`、`client_version`、`cli_version` 后经 `atomic.Pointer`（`SetIdentityOverrides`）热生效，并与登录/重登链路即时同步；`CLEARABLE_CFG` 补齐 `client_version` / `cli_version` 清空回落默认。
- **国际版全量升级与 `codebuddy.ai` 支持**：Global 默认升至 `5.11.7 / 2.176.0` 并补发 `X-Client-*`（`workbuddy-ai`）；`internal/auth` 与 `internal/upstream` 同时识别/路由 `workbuddy.ai` 与 `codebuddy.ai`，面板添加国际版时支持选站，重登与轮询补齐域名继承、`12151` 待落库重试、`12005/11212/11216` 终态透传、`410` 过期与非重叠轮询防覆盖。
- 发布前经独立子代理复核并修复域名丢失、前端并发轮询覆盖、`Pool==nil` 保护、`CLEARABLE_CFG`、`codebuddy.ai` Origin/X-Domain 与 `-race` 热更等问题。

### 1.34.0（2026-12-04）

- 账号池 CN / Global 分域：账号表按域分组，组头汇总账号数 / 可用 / 冷却 / 禁用（含待重登）/
  暂停 / 域级积分；顶部 KPI、到期提醒、模型锁池保持全池口径。
- 组头与顶部积分 KPI 排除企业版不限量的 `1<<40` 哨兵余额（与 `creditline.Snapshot`
  同口径），避免显示成万亿级「剩余积分」。
- 工具栏新增「全部 / CN / Global」筛选（`localStorage: wb2api.acctrealm.v1`，只影响表格）；
  Global 行不再渲染签到与成长任务；批量按钮 tooltip 与 Global 组头注记说明作用域。
- 空态、到期提醒、备注弹窗补 Global 域标；添加账号按当前筛选预选域，新号不在当前筛选时
  自动切到它的域。
- 修复 `table-layout: fixed` 下 tbody 组头 `colspan=9` 压窄账号列的问题：组头改为 9 个真实
  单元格 + 绝对定位 `.grp-main`，`layoutAcctGroupRows()` 按内容写回行高；1024 / 1440 账号列
  约 195 / 291px。
- 手机端筛选三等分、动作按钮 40px 换行，组头退成 `surface-2` 卡片。
- 文档新增 `docs/ui-v6/`（设计、断点、截图、验证）；发布前经三位独立复核。

### 1.33.0（2026-12-04）

- 新增峰谷识别（`internal/creditprice/levels.go`）：取最近 14 天逐小时拟合，整次分析统一按
  一个指标（输出价小时既够 4 个又覆盖 ≥10% 就用输出价，否则整体退到输入价）的对数做
  1 维 2-means；过四道门槛才认两档——倍数 ≥1.15、两簇断层 `min(峰)/max(谷) ≥ 1.08`、每簇 ≥2 个
  拟合且各占 ≥10%、跨度 ≥36h 时两档必须时间交错；任何一步失败一律退化为「无峰谷」，不猜。
- 新增 7×24 时段表（`profile.go`）：按「星期 × 小时」聚合，只返回有样本的格子；单格样本 <20
  时只给有效价（与小时曲线同口径）。「现在」取真实星期+小时，缺样本时按环形距离取绝对时间上
  最近的一格（跨 23→0 成立），并在响应里用 `ref_dow`/`ref_hour` 标注参考格。
- 面板：用量页的「实际积分价格」卡片删除（只留一行跳转），改为主从页 **「模型与价格」**（仍是
  `#models`）：左列模型列表 + 右列详情，详情固定顺序为 模型卡 → 现在 → 峰时 vs 谷时 → 7×24
  热力图 → 价格走势 → 口径与样本；≤1180px 切成列表 ⇄ 详情，详情顶部通栏返回条吸顶。
- API：`GET credit_prices` 新增 `series=none|auto|hour|day`、`model`、`profile=1`（需同时带
  `model`）参数；响应新增 `tz` / `tz_offset` / `now_hour` / `now_dow` / `window_from` / `window_to` /
  `totals.split_models`，逐模型新增 `levels` / `peak` / `off_peak` / `mix` / `now` / `profile`，
  曲线点新增 `ts` / `tier`。识别到峰谷时 `input/cache/output` 是**峰价**，谷价看 `off_peak`、
  混合价看 `mix`；「全部历史」时 `window_from` 填账本起点。
- 四位独立复核后的前端修复：① 缓存命中/无样本早退时也递增请求序号，迟到响应不再覆盖当前曲线；
  ② 时间范围切换与「刷新」在途时不再被静默吞掉（结束后按新窗口重放，且丢弃旧窗口结果）；
  ③ 「下次切换」按「星期×小时」绝对格推进，跨午夜不再算错；④ `ref_hour=0` 不再渲染成
  `undefined:00`（后端去掉 omitempty）；⑤ 免费模型显示「0 积分」而不是「—」；⑥ 上游 `"0.50x"`
  倍率不再渲染成 `×0.50x`；⑦ 价格账本失败与「本来没有样本」在价格卡/走势卡上分开呈现；⑧ 窄屏
  返回列表时恢复进入前的页面滚动位置。
- 曲线粒度改由真实窗口跨度决定：≤30 天按小时、>30 天按日（单模型 800 点上限内），x 轴刻度
  按服务端时区换算，和 tooltip / 热力图 / 「现在」同一口径；接口失败与「本来就没有样本」在界面
  上分开呈现。
- 文档：新增 `docs/ui-v5/`（设计决策、断点、截图、已知限制）；`docs/credit-prices.md` 重写；
  部署章节纠正 `systemd-run` 的脚本路径与干跑/正式部署用户一致性，并提示 Windows 工作区的
  `deploy-wb2api.sh` 是 CRLF、要用 LF 版本。

### 1.32.2（2026-12-03）

- 三位独立复核后的 P2 修复：缓存命中率只统计缓存维度已上报的样本；上期窗口改为
  `from - 1ns` 半开边界；回填改为最新文件优先；免费/付费混合窗口不再把三档显示成 0；
  峰谷簇按有效价排序、分档中位数逐档独立判断；`Stop` 后可再次 `Start`，落盘串行化。
- 面板：曲线截断时明确提示“只返回部分模型”；口径行改“账本自”；错误态不再被排序
  操作覆盖；实测价环比注释与实现一致。
- API：无窗口/无价格样本时不再返回 `0001-01-01T00:00:00Z`；文档同步缓存命中率、
  断档阈值、回填天数和版本条目层级。

### 1.32.1（2026-12-03）

- 修复实测价「较上期」在峰谷切换时误报：优先比较前一个等长窗口的**有效价**，
  避免上一次窗口只有谷时样本、基础输出价从 136 跳到 274 被显示成「+101%」；
  分档变化仍保留在悬停提示里。

### 1.32.0（2026-12-03）

- 新增 `internal/creditprice`：从逐请求 `usage.credit` 反推每个模型的输入 / 缓存 / 输出
  三档积分单价与有效价，单位「WorkBuddy 积分 / 百万 token」；三档用非负最小二乘，
  样本不足自动退化为两档或只给有效价。
- 用量页新增「实际积分价格」卡片：KPI、可切模型/指标的价格曲线、每模型价格表
  （倍率对照、置信度、较上期、最近调价）；模型与档位页在倍率下补一行实测价。
- 新账本 `data/credit-prices.json`：90 天小时桶 + 3 年日桶、30 秒防抖；首次启动从
  最近 7 天请求归档回填。纯观测展示，不参与选号 / 计费 / credit-floor，无新增配置项。
- 新增 `docs/credit-prices.md`；请求归档事件补 `cache_known`，新增 `reqlog.ScanArchive`。

### 1.31.0（2026-12-03）

- 请求归档新增 `upstream_model` / `upstream_provider`：来自 `usage.quota.model`（其次 `routing_info`），流式与非流式都采集；旧归档兼容，空值表示上游没报。
- 请求记录内联显示“实际 …”，新增“只看模型不一致”筛选与 `upstream_model` / `model_mismatch=1` 查询参数；stdout 不一致行尾追加 `up=`。
- 反代劣化看板新增「上游模型与不一致」：上游分布 + 请求 → 实际两个 tab，含请求/占比/平均 TPS/慢档占比/平均 TTFB/最近一次；上游标注率/不一致率只对 chat + responses 归档统计。
- 新增 `scripts/tps-report.py`：只读汇总 chat + responses 的 TPS，默认只算 TTFB>0 的流式请求，支持 `--mismatch` / `--by pair` / `--include-sync`。
- TPS 口径抽到 `internal/tokrate`，流水行、看板与脚本共用；`internal/modelid` 增加归一化（realm 前缀、标点、checkpoint 后缀不误判）。

## 文档同步

涉及以下变化时，发布提交必须同步对应文档：

- 配置字段 / 默认值：`config.example.json` + README 配置表 + [configuration.md](configuration.md)；
- API 端点 / 限制：README API 章 + [api.md](api.md)；
- 发布流程 / 产物：本文 + README 部署运维；
- 界面断点 / 视觉：`docs/ui-*` 归档或对应设计记录。
