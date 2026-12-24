# 面板视觉与交互 v7：编辑式数据账本

> **已被 v8 取代**：当前设计与交互以 [docs/ui-v8/README.md](../ui-v8/README.md) 为准；本文保留为 v7 历史快照。

> **文档性质**：当前设计与交互记录（快照，2026-12-14）。v7 已是默认面板；当前行为以 `internal/panel/web/*`、根 README 和代码为准。
> 截图使用合成数据（19 个账号、长邮箱、冷却/暂停/禁用/企业版、28 个到期批次、真实量级的请求与 token），不含真实账号、UID、凭证或请求正文。

## 为什么重做

旧面板把桌面 CSS、移动 CSS、控件 CSS 和 9 个视图的页面样式分散在多个补丁层里，`index.html` 内含约 2000 行样式，`app.js` 接近 1 万行。继续换色或加组件会继续放大维护成本。

v7 不是换皮，而是把壳层、信息架构和视觉语言一起重做：

- 9 个入口重组为 **总览 / 账号 / 观测 / 系统** 四个工作区。
- 默认进入总览，先回答“系统是否正常、哪里需要处理”。
- 账号池首屏只保留主列，详细用量与运维信息进入行详情抽屉。
- 使用原生表单控件，删除自定义下拉/日期选择器层。
- 页面资源改为零构建原生 ES Modules（`core / components / pages / charts`）+ 使用 cascade layers 拆分 CSS，不再把桌面样式塞进 HTML；`ui.js` 承接移动端表格字段标签、抽屉焦点和图表可读性。
- `/panel/` 使用 v7；旧的 `/panel/preview/` 以 308 重定向到默认入口，`/panel/classic/` 保留一个发布周期用于回退。

## 视觉语言

- **浅色账本**：暖纸底、墨黑文字、焦橙强调色、1px 细线、极小圆角。
- **深色夜间账本**：暖黑底、米白文字、低饱和焦橙；不使用纯黑。
- **字体**：自托管 IBM Plex Sans / IBM Plex Mono；中文回退苹方、微软雅黑或系统无衬线。字体文件与 OFL 许可随 `internal/panel/web/assets/fonts/` 打包。
- **数字**：KPI、积分、token、时间、UID 使用等宽字体与 tabular numerals。
- **表面**：不使用玻璃拟态、径向光晕、渐变主按钮或卡片悬浮抬升；阴影只用于弹层、抽屉和 toast。
- **品牌**：新“账本信号”标记，由账本行与上升折线组成。

### 账号池域色与列布局

- **CN** 使用蓝灰 `--realm-cn`，**Global** 使用焦橙 `--realm-global`；域色只承担身份识别，不复用成功 / 警告 / 错误状态色。
- 单域筛选在宽屏保持半栏密度，`<=1280px` 占满/堆叠；1281–1400px 为操作列预留更多宽度。
- 紧凑账号表正文操作列取消 legacy sticky；表头保持 sticky，内部滚动后仍与列对齐。状态限流详情允许折行，移动端操作列按整行 grid 排列，避免右列覆盖和名称/状态重叠。
- 开关恢复 40×22 胶囊和可见滑块；深色模式下标签使用高对比墨色，禁用按钮保持可读。

## 信息架构

| 工作区 | 二级页面 | 说明 |
|---|---|---|
| 总览 `#overview` | 总览 | 运行摘要、核心指标、异常队列、7 天趋势、最近活动、快捷动作 |
| 账号 `#accounts` | 账号池 `pool` / 积分构成 `packages` / 任务中心 `tasks` | 账号池默认展示 CN / Global 分组；行详情抽屉承载用量、失败、任务、到期批次与单价 |
| 观测 `#observability` | 用量 `usage` / 通道健康 `channel` / 模型与价格 `models` / 运行日志 `logs` | 图表、价格、通道事件和请求归档；日志继续服务端分页 |
| 系统 `#system` | API 密钥 `keys` / 配置 `config` / 安全 `security` | 密钥管理、分组配置、密码与会话策略 |

旧 hash 全部兼容：`#accounts`、`#usage`、`#packages`、`#channel`、`#taskscenter`、`#models`、`#keys`、`#config`、`#logs` 会映射到新的 canonical 路由。

## 交互与可访问性

- 原生 `select` / `datetime-local` / 文件输入 / 搜索框，统一 CSS 外观。
- 表格主列 + 行详情抽屉；所有折叠信息一次点击可达。
- 键盘焦点环、`aria-current`、`role=dialog`、`aria-live` toast。
- `prefers-reduced-motion` 下所有动画压到 0.01ms。
- 移动端使用顶部工作区切换 + 抽屉导航，二级页面横向标签。
- 触控目标按 44px 设计；320px 视口不横向溢出。
- 320–420px 的 KPI 保持两列；无数据图表缩短空白；账号池把次要批量动作收进「批量操作」菜单，危险确认默认聚焦取消。

## 截图

| 文件 | 场景 |
|---|---|
| [overview-1440-light.png](overview-1440-light.png) | 1440 宽浅色总览（全页，合成数据） |
| [overview-1440-dark.png](overview-1440-dark.png) | 1440 宽深色总览（全页） |
| [accounts-1440-light.png](accounts-1440-light.png) | 1440 宽账号池 CN / Global 双栏（全页） |
| [account-detail-1440-light.png](account-detail-1440-light.png) | 1440×900 账号行详情抽屉 |
| [accounts-390-light.png](accounts-390-light.png) | 390 宽手机账号池（全页） |
| [overview-390-light.png](overview-390-light.png) | 390 宽手机总览（全页） |

## 验证

- `node --check internal/panel/web/assets/js/app.js`、`theme-init.js`、`core/*.js`、`components/*.js`、`pages/*.js`、`charts/*.js`
- `node --test internal/panel/web_tests/*.test.mjs`
- `go test ./internal/panel`
- `go test ./...` / `go vet ./...`
- `node scripts/check-docs.js`
- 1440×900、1180×800、1024×768、768×1024、390×844、320×568 逐档检查横向溢出、键盘顺序、浅/深色和 reduced motion。
