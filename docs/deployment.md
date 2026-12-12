# 部署与升级

本文覆盖两种部署形态的可执行步骤。根 README 的 [部署运维](../README.md#部署运维) 保留发版原理、镜像构建细节与工具脚本说明。

## 0. 共同前置条件

```bash
git clone https://github.com/renleihaokun/workbuddy2api-panel.git
cd workbuddy2api-panel
cp config.example.json config.json
# 编辑 config.json：把 api_key 改成随机长串，并确认 TZ
openssl rand -hex 32
chmod 600 config.json
```

- `api_key` 为空 = 网关 `/v1/*` 与 `/status` 不鉴权；控制台是否开放由 `panel.auth.mode` 独立决定（空 mode 下有 api_key 走 legacy，没有则 none）。
- 首次登录控制台可用 `api_key`；进「控制台安全」设置独立密码后，`api_key` 只用于网关客户端。密码哈希可用 `./wb2api -hash-password` 预生成。
- `auths/`、`data/`、`config.json` 均属敏感数据，不能提交、不能打进公共镜像。
- 生产环境必须有 HTTPS 反向代理或只监听内网 / 本机。

## 1. Docker Compose（推荐）

```bash
# 启动 / 重建
PUID="$(id -u)" PGID="$(id -g)" docker compose up -d --build

# 查看状态与日志
docker compose ps
docker compose logs -f --tail=100
```

首次启动配置与目录必须存在：`docker-compose.yml` 以文件 bind mount 挂载 `config.json`；若该文件不存在，Docker 可能创建同名目录，导致容器启动失败。先 `cp config.example.json config.json`。

挂载目录权限导致 `auths/*.json.tmp: permission denied` 时，优先让容器使用宿主机当前 uid/gid（上面的 `PUID` / `PGID`），或按 README FAQ 将挂载目录 chown 给 `10001:10001`。

**健康检查语义**：`/healthz` 是账号池 readiness，不是进程 liveness。首次登录前返回 503 是预期行为；不要把空池的 unhealthy 当成启动失败。

升级：

```bash
git fetch --all --prune
git checkout <目标 tag 或 commit>
PUID="$(id -u)" PGID="$(id -g)" docker compose up -d --build
docker compose ps
```

回滚：切回上一版本 tag 后重建。`./auths`、`./data`、`./config.json` 是宿主目录，`docker compose down` 不会删除它们；但执行 `down -v` 前必须确认没有需要保留的卷数据。

## 2. 单文件二进制 + systemd

Release 包里的二进制文件名为 `wb2api`；升级时请复制 / 重命名为 `wb2api.new`，不要直接覆盖正在运行的 `wb2api`。

先确认目标机架构（`uname -m`）：Release 提供 `linux-amd64` / `linux-arm64` 两种包，二进制不通用，装错架构服务会以 `exec format error` 起不来。

约定示例（可按实际服务调整）：

- 代码 / 二进制目录：`~/workbuddy2api-panel`
- 二进制：`~/workbuddy2api-panel/wb2api`
- 服务：`workbuddy-panel.service`
- 配置：`~/workbuddy2api-panel/config.json`

### 2.1 发布前校验

```bash
sha256sum wb2api.new
strings wb2api.new | grep -F '<appVersion>'
```

> **`EXPECT` 要的是「二进制」的 sha256，不是 Release `checksums.txt` 里的那一串**：后者是
> `wb2api-panel-v<版本>-<平台>.tar.gz` / `.zip` 压缩包的摘要。用官方 Release 包部署时，顺序是
> 「先按 checksums.txt 校验压缩包 → 解包 → 再对解出来的 `wb2api` 算 sha256 当 `EXPECT`」。
> 2026-11-26 实测踩过：tarball `aee87e…` 与实际二进制 `8bd799…` 不是一回事，拿错会让 `deploy-wb2api.sh`
> 在干跑阶段就报 sha256 不匹配（脚本行为正确，是喂错了值）。

### 2.2 干跑（不替换、不重启）

```bash
cd ~/workbuddy2api-panel
sudo env EXPECT='<sha256>' VER='<appVersion>' NEW=./wb2api.new BIN=./wb2api DRY_RUN=1 \
  bash "$PWD/deploy-wb2api.sh"
sudo cat deploy-last-status   # 期望 DRY_RUN_OK version=<appVersion>
```

### 2.3 正式滚动更新

```bash
cd ~/workbuddy2api-panel
sudo env EXPECT='<sha256>' VER='<appVersion>' VERIFY_KEY='<有效网关密钥>' HEALTH_TIMEOUT=160 \
  bash "$PWD/deploy-wb2api.sh"

sudo cat deploy-last-status
sudo cat deploy-<时间戳>.log
```

> **为什么要写 `"$PWD/deploy-wb2api.sh"` 而不是 `./deploy-wb2api.sh`**：脚本开头会 `cd` 到自身所在目录，
> 再用 `./wb2api` 找线上二进制。若经 `systemd-run` 启动，单元的工作目录是 `/`，相对路径会让它在 `/`
> 里找不到脚本、或找到脚本却在错误目录里找 `wb2api`。坚持用 `systemd-run` 抗 SSH 断线时写
> `systemd-run --unit=wb2api-deploy --collect --same-dir -p Type=exec --pipe env ... bash ./deploy-wb2api.sh`
> （`--same-dir` 与 `--working-directory=` 都需要 systemd ≥240）。老系统就直接
> `sudo env EXPECT=… VER=… bash /绝对路径/deploy-wb2api.sh`，代价是 SSH 掉线会中断部署脚本
> （脚本自己的 restart/健康检查失败回滚仍然有效，但「跑到一半被杀」不在回滚覆盖范围内）。
> 并把 `deploy-last-status` 的时间戳当判据——`systemd-run` 默认 `Type=simple`，脚本还没跑就可能先返回 0。
>
> 干跑与正式部署请用同一个用户（都加 `sudo`）：`deploy-last-status` 与日志按 `umask 077` 创建，root 写过
> 之后普通用户再干跑会 permission denied。

> 脚本默认 `umask 077`，日志与 `deploy-last-status` 仅部署用户（`systemd-run` 下为 root）可读；
> 以普通账号查看请加 `sudo`，或按团队需要 `chmod 0640` 并配好组。

脚本行为：

- 校验新二进制 sha256 与版本串，并在 `DRY_RUN=1` 时也执行配置与 systemd 环境代理安全检查；
- 备份当前二进制为 `wb2api.bak-<时间戳>`，并备份 `auths/`、`data/`、`config.json` 为 0600 的 tar.gz；
- 原子替换（同目录 `mv`）；
- `systemctl restart workbuddy-panel`；
- 轮询 `/healthz`，校验 `X-Service=workbuddy2api` 与 `X-Version=<VER>`；失败自动回滚到备份并再次重启；
- `VERIFY_KEY` 正式部署必填：先确认无 key 的 `/status` 返回 `401`，再确认正确 key 返回 `200`；未通过会回滚且不会写 `SUCCESS`；
- 结果写入 `deploy-last-status` 与逐次日志。

前提：当前运行的服务确实使用脚本里的 `BIN` 与 `SERVICE`。如果生产布局不同，显式传 `BIN=/path/to/wb2api SERVICE=...`，并在干跑后确认路径。

### 2.4 健康检查与回滚边界

`/healthz` 在空池或所有账号不可用时返回 503，这是 readiness 设计。因此：

- 新版本发布后若账号池本来为空，部署脚本会判失败并回滚；首次部署请先完成登录，或在维护窗口临时使用其他探针；
- 回滚只恢复**二进制**；脚本会先创建外部状态备份，但不会自动覆盖 `auths/`、`data/`、`config.json`，需要时按备份人工处理；
- 脚本不执行数据库迁移，也不删除 `auths/`、`data/`。

## 3. 时区与定时任务

裸机 / systemd 部署必须显式设置 `TZ`：

```ini
# /etc/systemd/system/workbuddy-panel.service.d/50-timezone.conf
[Service]
Environment=TZ=Asia/Shanghai
```

```bash
sudo systemctl daemon-reload
sudo systemctl restart workbuddy-panel
```

否则 `[9, 21]` 等小时会按系统时区解释，看板的小时 / 日桶也会错位。已有 UTC 桶数据需要先停服再迁移：

```bash
python3 scripts/migrate_tz.py <data-dir>          # 演练，不写入
python3 scripts/migrate_tz.py <data-dir> --apply  # 先停服后再执行
```

日桶无法直接平移，脚本会拒绝并提示人工折叠。

## 4. 发布前检查清单

- [ ] 目标 tag 与 `cmd/server/main.go` 的 `appVersion` 一致（去掉 `-panel`）。
- [ ] Release 包含 `checksums.txt`，本地已校验。
- [ ] 已确认服务器使用的服务名 / 二进制路径。
- [ ] 若配置了并网灾备机，确认其按当前运维约定停机待命或已对齐目标版本与回滚基线（单机运行则跳过）。
- [ ] 已备份 `auths/`、`data/state.json`、`config.json`（或确认现有备份可用）。
- [ ] 干跑通过；正式执行后 `deploy-last-status` 为 `SUCCESS`。
- [ ] 回滚路径已验证（至少知道上一版本 tag / 备份二进制位置）。
