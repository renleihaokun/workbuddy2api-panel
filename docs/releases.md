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

## 产物

| 渠道 | 内容 |
|---|---|
| GitHub Release | Windows amd64 zip；Linux amd64 / arm64 tar.gz；macOS amd64 / arm64 tar.gz；`checksums.txt` |
| GHCR | 多架构镜像 `linux/amd64`、`linux/arm64`；tag 含版本、主次版本、sha 等 |

Release 资产含二进制、`config.example.json`、README 与 `deploy-wb2api.sh`；不含 `auths/`、`data/`。生产部署脚本既可从 Release 包取，也可从源码仓库同步到服务器。

## 回滚

- Git tag 回退不能覆盖已发布资产；回滚以部署上一版本二进制 / 镜像为准。
- 单文件部署使用 `deploy-wb2api.sh`；发布前先 `DRY_RUN=1` 校验，再正式执行。
- 生产回滚步骤与备份边界见 [deployment.md](deployment.md) 与 [operations.md](operations.md)。

## 版本记录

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
