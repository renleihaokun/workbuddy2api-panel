# 面板视觉与交互 v6：账号池 CN / Global 分域

> **文档性质**：当前设计与交互记录（快照，2026-12-04）。当前行为以 `internal/panel/*` 与根 README 为准。
> 截图使用**合成数据**（15 CN + 4 Global，含冷却 / 禁用 / 待重登 / 暂停 / 企业版不限量 / 空积分 / 长邮箱），不含真实账号、UID、请求正文或任何凭证。截图取自 1.33 预览构建，布局与 1.34.0 一致；侧栏版本胶囊仍显示 `v1.33.0-panel`。

## 为什么改

旧账号池只有一张混排表：Global 行仅在昵称后挂一枚「国际版」小徽标。CN 多、Global 少时，运维要逐行找徽标才能回答「两个域各多少、各自健康与积分如何」；顶部 KPI 与到期提醒也全是混池口径。

## 结论

- 账号表按 **CN 国内版 / Global 国际版** 分组；每组一个跨行组头：域名徽标、账号数、可用 / 冷却 / 禁用（含待重登）/ 暂停、域级积分汇总。
- 卡片工具栏新增 `全部 / CN / Global` 分段筛选；默认「全部」，选择写入 `localStorage: wb2api.acctrealm.v1`，非法值回退全部。筛选只影响表格，不改变顶部 KPI / 到期提醒 / 模型锁池的全池口径。
- 顶部 7 张 KPI 保持全池；域级明细放在组头，避免把顶部拆成两套。
- Global 行保留「国际版」徽标；`global` 行不渲染签到、⋯ 菜单不出现成长任务（与 scheduler 的 D4 门控一致）。企业版逻辑不变。
- 批量按钮仍为全池口径；tooltip 标明作用域（签到 / 旅行 / 补偿仅 CN，活跃上报 / 保活 / 昵称同步含 Global），Global 组头另有「签到 / 旅行 / 补偿不适用」注记。
- 空态：全池为空走全池空态；筛选到某域为空时保留组头（解释筛选）并给带域预选的「添加 X 账号」CTA。
- 到期提醒与备注弹窗给 Global 账号加前置「国际版」小标。

## 关键设计决策

### 1. 组内分组，而不是两张表 / 页面级 Tab

- 两张独立表要维护两套 thead、列宽预算与手机卡片化；默认还看不到另一域。
- 页面级 Tab 会隐藏一域，失去「同时对比」。
- 组内分组只维护一套表格；默认同时看到两域，筛选只做聚焦。

### 2. 组头不用 colspan=9

`table-layout: fixed` 下，tbody 里 `colspan=9` 的单元格会被算进列宽（Chrome 实测账号列被压到 ~49px）。组头因此改成 **9 个真实单元格**：

- 首列 `th[scope=rowgroup]` 宽 0，`.grp-main` 绝对定位横跨整行；
- 其余 8 个空 `td` 提供行背景与分隔线；
- `layoutAcctGroupRows()` 按内容实际高度写回行高，并按行相对表格的偏移设置 `top`；窗口跨 1000px 断点或文案折行时重算。

### 3. 渐变放在 tr，不放在单元格

每个单元格各画自己的渐变会在列边界出现竖直接缝；改成 `tr` 上一条渐变 + 单元格透明，整条组头是连续色带。移动端组头退成 `surface-2` 卡片，`.grp-main` 改回静态布局。

### 4. 域级汇总是「现算」的

组头的可用 / 冷却 / 禁用 / 暂停直接用 `overview.accounts[].realm` + 与行标签同一个 `acctStateOf()` 现算，不新增后端 API。积分只汇总有限数字：缺失显示 `—`；`credits_total=-1` 的企业版不限量账号只计「不限量」，它对应的 `credits` 是 `1<<40` 哨兵，**剩余和总额都不计入**（与 `creditline.Snapshot` 同口径）。

### 5. 域筛选不做成「页面级」

顶部 KPI / 到期提醒 / 模型锁池仍是全池；筛选只回答「我现在只看哪个域」。这样全池总览不会被筛掉，也不会让用户误以为积分总额变了。

## 断点与布局

| 宽度 | 账号池 |
|---|---|
| ≥1001 | 工具栏一行（空间不够时动作换行）；组头 absolute 横跨整行；表格吸顶表头 + 内部滚动 |
| 1001–1400 | 按宽度依次收起「最近成功」（≤1400）/「在途」（≤1240）/「用量」（≤1150）；账号列始终吃余量；组头内容可折行，由 JS 撑高 |
| ≤1000 | 手机壳层：筛选三等分 40px、动作按钮 40px 换行；组头变成 `surface-2` 卡片；账号行仍是既有卡片重排 |
| ≤390 | 组头内容自然折行；筛选 / 动作不横向溢出 |

## 验证

- `node --check internal/panel/app.js` / `mobile.js` / `controls.js`
- `go test ./internal/panel`（含新增分域 / 筛选 / 汇总 / 空态 / 列宽契约用例）
- `go test ./...` / `go vet ./...` / `node scripts/check-docs.js`
- 本地 preview（合成数据）在 1440×900、1024×768、768×1024、390×844、320×568 逐档检查：
  - 组头内容与行对齐；账号列在 1024 / 1440 约 195–204px / 291–300px（差值来自滚动条与测量口径），不再被 colspan 压窄；
  - `document.documentElement.scrollWidth <= innerWidth`，表格 `scrollWidth <= clientWidth`；
  - 筛选切换无请求、计数 / `aria-pressed` / localStorage 同步，刷新后保持；
  - Global 组头注记、Global 行无签到、到期提醒 / 备注前置域标；
  - 深色 / 浅色、控制台无错误。
- Lighthouse 桌面 snapshot（2026-12-04）：Accessibility 100 / Best Practices 100 / SEO 100；无 CI 门禁。组头用 `th[scope=rowgroup]`，`mobile.js` 不会再把它覆写成 `cell`。

## 截图

| 文件 | 场景 |
|---|---|
| [accounts-realms-1440-dark.webp](accounts-realms-1440-dark.webp) | 1440×900 深色：全部账号，CN 组头 + 筛选 + 工具栏 |
| [accounts-realms-1440-light.webp](accounts-realms-1440-light.webp) | 1440×900 浅色：同上 |
| [accounts-realms-1440-global-dark.webp](accounts-realms-1440-global-dark.webp) | 1440×900 深色：筛选 Global，国际版组头 / 无签到 / 注记 |
| [accounts-realms-1024-dark.webp](accounts-realms-1024-dark.webp) | 1024×768：工具栏折行、账号列不被压窄、组头色带 |
| [accounts-realms-390-dark.webp](accounts-realms-390-dark.webp) | 390×844 手机：筛选 / 动作 / CN 组头卡片（2x） |
| [accounts-realms-390-global-dark.webp](accounts-realms-390-global-dark.webp) | 390×844 手机：Global 组头卡片 + 国际版行（2x） |

## 明确没做

- 不改 `panel.go` / `pool` / `scheduler` / `auth` / 配置 / 状态文件；不新增 API。
- 不拆顶部 7 张 KPI，不做页面级域筛选。
- 不做按域批量任务 / 按域余额刷新；按钮仍是全池口径。
- 不做组头 sticky / 折叠、不做账号表内搜索 / 排序。
- 不改模型锁池表（已有「域」列）与用量页「按域」维度。
