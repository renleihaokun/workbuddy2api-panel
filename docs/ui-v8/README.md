# 面板视觉与交互 v8：账本 2.0

> **文档性质**：v8 设计与交互快照（2026-12-24）。当前默认入口仍是 `/panel/`，行为以 `internal/panel/web/*`、根 README 和代码为准。
> 截图由 `scripts/panel-preview/` 的合成夹具生成（19 个账号、168 个用量点、长邮箱与多状态账号），不含真实账号、UID、凭证或请求正文。

## 为什么改

v7 已经搭好四个工作区和编辑式账本的外壳，但业务页仍大量沿用旧面板的渲染与样式：账号池首屏被统计卡、到期提醒和补偿卡推得很靠后，工具栏塞满批量按钮，标签、按钮和分段控件各有一套，数字格式化也重复了三份。v8 把这些遗留问题收口成一套可回归的基线：

- 账号池首屏先给账号表；到期提醒和官方补偿默认折叠，用户展开后记住选择。
- 批量动作收进「批量操作」菜单，桌面端也只保留一个入口；工具栏在 1440 宽一行放下，1024 宽最多两行。
- 统一按钮、标签、徽标、卡片头、分段控件和状态块；Global 域色改为紫灰，不再与主操作抢焦橙。
- 总览重排为「摘要 / 需要处理 / 运行状态 / 趋势 / 最近活动」，告警可直达对应筛选现场。
- 图表补上 Y 轴刻度、图例和可读时间标签；用量、请求日志、模型价格和配置页按同一套账本语言对齐。
- 配置页增加左侧目录、搜索和「需重启 / 即时生效」标记，长说明折叠为可展开的 `<details>`。
- 新增本地预览夹具、84 张截图自检和对比度检查，后续改 UI 可以重复验证。

## 视觉语言

- **浅色账本**：暖纸底、墨黑文字、焦橙强调色、1px 细线、小圆角；阴影只留给弹层、抽屉和 toast。
- **深色夜间账本**：暖黑底、米白文字、低饱和强调色；所有新层级 CSS 使用 token，不写死颜色。
- **字体**：自托管 IBM Plex Sans / IBM Plex Mono；中文回退系统无衬线；KPI、积分、token、时间、UID 使用等宽数字。
- **域色**：CN 为蓝灰 `--realm-cn`，Global 为紫灰 `--realm-global`；域色只承担身份识别，不复用成功 / 警告 / 错误色。
- **层级**：顶栏只保留面包屑 + 页面名；页面标题不再重复英文 eyebrow。数字、标签和辅助说明按 `tokens.css` 的字号与对比度约束收敛。
- **状态**：`.tag`、`.realm-tag`、`.grp-badge`、`.gstat` 和 `.state-block` 各司其职；可点击的开关和分段控件带 `aria-pressed`，图标按钮带 `aria-label`。

## 信息架构

| 工作区 | 二级页面 | 说明 |
|---|---|---|
| 总览 `#overview` | 总览 | 运行摘要、KPI 账本、需要处理、运行状态、7 天趋势、最近活动、快捷动作 |
| 账号 `#accounts` | 账号池 `pool` / 积分构成 `packages` / 任务中心 `tasks` | 账号池默认 CN / Global 双栏；行详情抽屉承载用量、失败、任务、到期批次与单价；到期和补偿默认折叠 |
| 观测 `#observability` | 用量 `usage` / 通道健康 `channel` / 模型与价格 `models` / 运行日志 `logs` | 用量图表、通道健康、模型价格对齐、请求归档和分页 |
| 系统 `#system` | API 密钥 `keys` / 配置 `config` / 安全 `security` | 密钥管理、可搜索的分组配置、密码与会话策略 |

旧 hash 仍兼容：`#accounts`、`#usage`、`#packages`、`#channel`、`#taskscenter`、`#models`、`#keys`、`#config`、`#logs` 会映射到 canonical 路由；`/panel/classic/` 保留用于回退，本批不退役。

## 交互与可访问性

- 账号表行名可键盘打开详情抽屉；抽屉支持焦点圈闭、Esc 关闭和关闭后焦点归还。
- 批量操作菜单在桌面和手机共用；主操作只留一个，危险动作确认默认聚焦取消。
- 移动端使用顶部工作区切换、抽屉导航和二级页横向标签；320–420px 的 KPI 保持两列，顶部操作在 320px 仍可点按且不溢出。
- 触控目标在 ≤1000px 按 44px 设计；`prefers-reduced-motion` 下动画压到 0.01ms；toast 使用 `role=status` + `aria-live=polite`。
- 配置搜索只隐藏字段、不移出表单，保存时仍提交完整字段；清空搜索恢复全部字段。
- 浅色和深色正文 / 语义色组合均通过 `scripts/panel-preview/contrast.mjs` 的 4.5:1 检查。

## 截图

| 文件 | 场景 |
|---|---|
| [overview-1440-light.png](overview-1440-light.png) | 1440×900 浅色总览（快捷动作、KPI、需要处理、运行状态） |
| [overview-1440-dark.png](overview-1440-dark.png) | 1440×900 深色总览 |
| [accounts-1440-light.png](accounts-1440-light.png) | 1440×900 账号池：7 列账本统计、单行工具栏、CN / Global 双栏 |
| [accounts-390-light.png](accounts-390-light.png) | 390×844 浅色手机账号池（折叠提醒、两列统计、紧凑顶部栏） |
| [accounts-390-dark.png](accounts-390-dark.png) | 390×844 深色手机账号池 |
| [packages-1440-light.png](packages-1440-light.png) | 1440×900 积分构成与剩余积分走势 |
| [usage-1440-light.png](usage-1440-light.png) | 1440×900 用量总览与 token 时序 |
| [config-1440-light.png](config-1440-light.png) | 1440×900 配置页目录、搜索与分组表单 |

## 验证

在仓库根目录执行：

```powershell
node --check internal/panel/web/assets/js/app.js
# 对 internal/panel/web/assets/js/**/*.js 逐个 node --check
node --test internal/panel/web_tests/routes.test.mjs
node scripts/panel-preview/contrast.mjs
node scripts/panel-preview/shoot.mjs
node scripts/check-docs.js
go test ./internal/panel
go vet ./internal/panel
```

本机截图脚本使用 Edge/Chrome 的 CDP 精确校准视口（需要 Node 22+ 的内置 `WebSocket`），运行后生成 6 档视口 × 浅色 / 深色 × 7 个页面共 84 张 PNG 和 `scripts/panel-preview/out/report.json`。本轮结果：84 通过 / 0 失败；`contrast.mjs` 全部组合 ≥ 4.5:1；`go test ./internal/panel` 与 `go vet ./internal/panel` 通过。

预览夹具和服务说明见 [scripts/panel-preview/README.md](../../scripts/panel-preview/README.md)。
