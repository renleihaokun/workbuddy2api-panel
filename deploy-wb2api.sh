#!/usr/bin/env bash
# deploy-wb2api.sh — 单文件二进制的滚动更新（生产机在仓库根目录执行）。
#
# 必填：EXPECT=<新二进制 sha256>  VER=<appVersion，例如 1.27.1-panel>
# 可选：NEW=./wb2api.new  BIN=./wb2api  SERVICE=workbuddy-panel
#       HEALTH_URL=http://127.0.0.1:7863/healthz  HEALTH_TIMEOUT=160  DRY_RUN=1
# 正式部署必填：VERIFY_KEY=<有效网关密钥>（/status 鉴权烟测；未设置则失败并回滚）
#
# 权限：生产机为「ubuntu 用户 + 免密 sudo」时可直接执行（脚本自动给 install / mv /
#       systemctl 加 sudo 前缀）；root 执行则不加。不再要求必须 root 登录。
#
# DRY_RUN=1 仍执行配置/环境代理安全门禁与 sha256 / 版本校验，不动文件、不重启服务。
set -Eeuo pipefail

# 部署日志/状态/临时文件可能含账号、路径等信息：默认只给属主读写。
umask 077

log() { printf '[%s] %s\n' "$(date '+%F %T')" "$*" | tee -a "$LOG"; }
finish() { printf '%s\n' "$1" >"$STATUS_FILE"; }
on_error() {
  local rc=$?
  finish "FAILED rc=${rc} at $(date '+%F %T') log=${LOG}"
  printf '[%s] 部署失败（rc=%s），日志：%s\n' "$(date '+%F %T')" "$rc" "$LOG" >&2
  exit "$rc"
}

cd -- "$(dirname -- "$0")"
STAMP="$(date +%Y%m%d-%H%M%S)"
LOG="deploy-${STAMP}.log"
STATUS_FILE="deploy-last-status"
trap on_error ERR

EXPECT="${EXPECT:-}"
VER="${VER:-}"
NEW="${NEW:-./wb2api.new}"
BIN="${BIN:-./wb2api}"
SERVICE="${SERVICE:-workbuddy-panel}"
HEALTH_URL="${HEALTH_URL:-http://127.0.0.1:7863/healthz}"
# auth pending 恢复/启动回填在异常卷上可能超过默认 30s；默认留足窗口，
# 否则会把“正在恢复新 RT”误判成启动失败并回滚。
HEALTH_TIMEOUT="${HEALTH_TIMEOUT:-160}"
VERIFY_KEY="${VERIFY_KEY:-}"
VERIFY_URL="${VERIFY_URL:-${HEALTH_URL%/healthz}/status}"
SKIP_AUTH_VERIFY="${SKIP_AUTH_VERIFY:-0}"
DRY_RUN="${DRY_RUN:-0}"

require_cmd() { command -v "$1" >/dev/null 2>&1 || { log "缺少命令：$1"; exit 1; }; }

config_unsafe_keys() {
  python3 - "$1" <<'PY'
import json
import sys

try:
    with open(sys.argv[1], encoding="utf-8") as f:
        doc = json.load(f)
except Exception as exc:
    print(f"invalid config.json: {exc}", file=sys.stderr)
    raise SystemExit(2)

unsafe = set()
def walk(value):
    if isinstance(value, dict):
        for key, child in value.items():
            if isinstance(key, str) and key.casefold() in {"passthrough_ip", "env_proxy"} and child is True:
                unsafe.add(key.casefold())
            walk(child)
    elif isinstance(value, list):
        for child in value:
            walk(child)

walk(doc)
print(" ".join(sorted(unsafe)))
PY
}

[[ -n "$EXPECT" ]] || { log '必须设置 EXPECT=<新二进制 sha256>'; exit 1; }
[[ -n "$VER" ]] || { log '必须设置 VER=<新二进制 appVersion>'; exit 1; }
[[ -f "$NEW" ]] || { log "找不到新二进制：$NEW"; exit 1; }

require_cmd sha256sum
ACTUAL="$(sha256sum "$NEW" | awk '{print $1}')"
[[ "$ACTUAL" == "$EXPECT" ]] || { log "sha256 不匹配：期望 ${EXPECT}，实际 ${ACTUAL}"; exit 1; }
# 直接扫二进制，不要用 `strings | grep -q`：脚本开了 pipefail，grep -q 命中后
# 提前退出会让 strings 收到 SIGPIPE（141），整条管道被误判成失败。
grep -aFq -- "$VER" "$NEW" || { log "新二进制中找不到版本串：${VER}"; exit 1; }
log "校验通过：sha256=${ACTUAL} version=${VER}"

[[ -f "$BIN" ]] || { log "找不到当前二进制：$BIN"; exit 1; }
require_cmd python3
if [[ -f config.json ]]; then
  if ! unsafe_config="$(config_unsafe_keys config.json)"; then
    log "拒绝部署：config.json 无法解析，不能确认反代/代理开关已关闭。"
    exit 1
  fi
  if [[ -n "$unsafe_config" ]]; then
    log "拒绝部署：config.json 仍有不安全开关：${unsafe_config}；请先改为 false。"
    exit 1
  fi
fi
require_cmd systemctl
require_cmd curl
require_cmd install
require_cmd tar

# 生产机是「ubuntu 用户 + 免密 sudo」（见仓库根 AGENTS.md），而 systemctl restart
# 需要 root：直接调用会被 polkit 拒（"Access denied ... requires interactive
# authentication"），脚本会在替换二进制后走到 rollback。所以非 root 时给
# install / mv / systemctl 统一加 sudo 前缀；root 执行时保持原样（不依赖 sudo 存在）。
SUDO=""
if [[ "$(id -u)" != "0" ]]; then
  require_cmd sudo
  sudo -n true 2>/dev/null || { log "当前非 root 且 sudo 需要密码：请用 root 执行，或配置免密 sudo"; exit 1; }
  SUDO="sudo"
fi

check_unsafe_outbound_env() {
  local name service_env env_files pass_env line path
  for name in HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy; do
    if [[ -n "${!name:-}" ]]; then
      log "拒绝部署：当前环境设置了 ${name}；旧版回滚可能继承代理，新增反代头/泄露代理链。请先 unset。"
      exit 1
    fi
  done
  for name in WB2A_PASSTHROUGH_IP WB2A_ENV_PROXY; do
    case "${!name:-}" in
      1|true|TRUE|yes|YES)
        log "拒绝部署：当前环境设置了 ${name}=${!name}；请先 unset 或设为 false。"
        exit 1
        ;;
    esac
  done
  if [[ -f config.json ]] && grep -Eq '"env_proxy"[[:space:]]*:[[:space:]]*true' config.json; then
    log "拒绝部署：config.json 仍有 upstream.env_proxy=true；旧版回滚可能读取环境代理。请先改为 false。"
    exit 1
  fi

  if ! service_env="$($SUDO systemctl show "$SERVICE" -p Environment --value 2>/dev/null)"; then
    log "拒绝部署：无法读取 systemd 服务 ${SERVICE} 的环境，不能确认回滚路径安全。"
    exit 1
  fi
  if printf '%s\n' "$service_env" | grep -Eiq '(^|[[:space:]])(HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|http_proxy|https_proxy|all_proxy|WB2A_PASSTHROUGH_IP|WB2A_ENV_PROXY)='; then
    log "拒绝部署：systemd 服务环境含代理/透传变量；请先清理 drop-in 后再部署。"
    exit 1
  fi
  # manager 级变量可能被服务继承，但不会出现在上面的 service Environment 属性里。
  if ! manager_env="$($SUDO systemctl show-environment 2>/dev/null)"; then
    log "拒绝部署：无法读取 systemd manager 环境，不能确认服务不会继承代理变量。"
    exit 1
  fi
  if printf '%s\n' "$manager_env" | grep -Eiq '(^|[[:space:]])(HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|http_proxy|https_proxy|all_proxy|WB2A_PASSTHROUGH_IP|WB2A_ENV_PROXY)='; then
    log "拒绝部署：systemd manager 环境含代理/透传变量；请先清理后再部署。"
    exit 1
  fi
  if ! default_env="$($SUDO systemctl show -p DefaultEnvironment --value 2>/dev/null)"; then
    log "拒绝部署：无法读取 systemd DefaultEnvironment，不能确认服务不会继承代理变量。"
    exit 1
  fi
  if printf '%s\n' "$default_env" | grep -Eiq '(^|[[:space:]])(HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|http_proxy|https_proxy|all_proxy|WB2A_PASSTHROUGH_IP|WB2A_ENV_PROXY)='; then
    log "拒绝部署：systemd DefaultEnvironment 含代理/透传变量；请先清理后再部署。"
    exit 1
  fi
  if ! env_files="$($SUDO systemctl show "$SERVICE" -p EnvironmentFiles --value 2>/dev/null)"; then
    log "拒绝部署：无法读取 systemd 服务 ${SERVICE} 的 EnvironmentFiles。"
    exit 1
  fi
  if ! pass_env="$($SUDO systemctl show "$SERVICE" -p PassEnvironment --value 2>/dev/null)"; then
    log "拒绝部署：无法读取 systemd 服务 ${SERVICE} 的 PassEnvironment。"
    exit 1
  fi
  if printf '%s\n' "$pass_env" | grep -Eiq '(^|[[:space:]])(HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|http_proxy|https_proxy|all_proxy|WB2A_PASSTHROUGH_IP|WB2A_ENV_PROXY)([[:space:]]|$)'; then
    log "拒绝部署：systemd PassEnvironment 含代理/透传变量；请先清理 drop-in 后再部署。"
    exit 1
  fi
  while IFS= read -r line; do
    [[ -n "$line" ]] || continue
    # EnvironmentFiles 可能输出 systemd 的可选文件前缀 `-/path`；必须先剥掉
    # 前缀再检查，否则会跳过合法的 EnvironmentFile。含空格/转义/引号的路径
    # 不尝试猜测分词，直接 fail-closed，避免漏检某个代理配置文件。
    read -r -a env_paths <<< "$line"
    for raw_path in "${env_paths[@]}"; do
      path="${raw_path#-}"
      path="${path%\"}"; path="${path#\"}"
      if [[ "$path" != /* || "$raw_path" == \"* || "$raw_path" == *\\* || "$path" == *\"* ]]; then
        log "拒绝部署：无法安全解析服务 EnvironmentFile 路径：${line}；请改用无空格路径。"
        exit 1
      fi
      if ! $SUDO test -e "$path"; then
        if [[ "$raw_path" == -* ]]; then
          continue
        fi
        log "拒绝部署：服务 EnvironmentFile ${path} 不存在，不能确认代理变量已清理。"
        exit 1
      fi
      if ! $SUDO test -r "$path"; then
        log "拒绝部署：服务 EnvironmentFile ${path} 不可读，不能确认代理变量已清理。"
        exit 1
      fi
      grep_rc=0
      $SUDO grep -Eiq -- '(^|[[:space:]])(HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|http_proxy|https_proxy|all_proxy|WB2A_PASSTHROUGH_IP|WB2A_ENV_PROXY)=' "$path" 2>/dev/null || grep_rc=$?
      case "$grep_rc" in
        0)
          log "拒绝部署：服务 EnvironmentFile ${path} 含代理/透传变量；请先清理。"
          exit 1
          ;;
        1) ;;
        *)
          log "拒绝部署：读取服务 EnvironmentFile ${path} 失败，不能确认代理变量已清理。"
          exit 1
          ;;
      esac
    done
  done <<< "$env_files"
}

check_unsafe_outbound_env

# 安全检查必须先于 DRY_RUN_OK：干跑不能只证明 sha/版本，还必须证明
# systemd/环境没有可能把反代或代理信息带到上游的变量。
if [[ "$DRY_RUN" == "1" ]]; then
  finish "DRY_RUN_OK version=${VER} at $(date '+%F %T') log=${LOG}"
  exit 0
fi

health_response() {
  # 不用 -f：需要精确拿到状态码；3xx 不能被误当成健康。
  curl -sS --max-time 5 -D - -o /dev/null -w '\nHTTP_CODE:%{http_code}\n' "$HEALTH_URL" 2>/dev/null
}

health_header_matches() {
  local headers="$1" want_name="$2" want_value="$3"
  printf '%s\n' "$headers" | awk -v want_name="$want_name" -v want_value="$want_value" '
    BEGIN { IGNORECASE=1 }
    {
      line=$0; sub(/\r$/, "", line)
      pos=index(line, ":"); if (!pos) next
      name=substr(line, 1, pos-1); gsub(/^[ \t]+|[ \t]+$/, "", name)
      if (tolower(name) != tolower(want_name)) next
      value=substr(line, pos+1); gsub(/^[ \t]+|[ \t]+$/, "", value)
      if (value == want_value) ok=1
    }
    END { exit ok ? 0 : 1 }
  '
}

health_service_ok() {
  local resp code headers
  resp="$(health_response)" || return 1
  code="$(printf '%s\n' "$resp" | sed -n 's/^HTTP_CODE://p' | tail -1)"
  [[ "$code" == "200" ]] || return 1
  headers="$(printf '%s\n' "$resp" | sed '/^HTTP_CODE:/d')"
  health_header_matches "$headers" "X-Service" "workbuddy2api"
}

health_ok() {
  local resp code headers
  resp="$(health_response)" || return 1
  code="$(printf '%s\n' "$resp" | sed -n 's/^HTTP_CODE://p' | tail -1)"
  [[ "$code" == "200" ]] || return 1
  headers="$(printf '%s\n' "$resp" | sed '/^HTTP_CODE:/d')"
  health_header_matches "$headers" "X-Service" "workbuddy2api" || return 1
  health_header_matches "$headers" "X-Version" "$VER"
}

verify_auth() {
  if [[ "$SKIP_AUTH_VERIFY" == "1" ]]; then
    log "拒绝把未做鉴权烟测的部署标记为成功：SKIP_AUTH_VERIFY=1 仅用于人工应急排查，不能生成 SUCCESS。"
    return 1
  fi
  if [[ -z "$VERIFY_KEY" ]]; then
    log "拒绝把未做鉴权烟测的部署标记为成功：正式部署必须设置 VERIFY_KEY。"
    return 1
  fi
  local code
  code="$(curl -sS --max-time 5 -o /dev/null -w '%{http_code}' "$VERIFY_URL")"
  [[ "$code" == "401" ]] || { log "鉴权反向烟测失败：无 key 得到 HTTP ${code}（应为 401）"; return 1; }
  code="$(curl -sS --max-time 5 -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $VERIFY_KEY" "$VERIFY_URL")"
  [[ "$code" == "200" ]] || { log "鉴权正向烟测失败：正确 key 得到 HTTP ${code}（应为 200）"; return 1; }
  log "鉴权烟测通过：${VERIFY_URL}"
}

BACKUP="${BIN}.bak-${STAMP}"
TMP="${BIN}.new-${STAMP}"
DATA_BACKUP="${DATA_BACKUP:-${BIN}.data-backup-${STAMP}.tar.gz}"
$SUDO install -m 0755 "$BIN" "$BACKUP"
ROLLBACK_VER="${ROLLBACK_VER:-$(grep -aoE '[0-9]+\.[0-9]+\.[0-9]+-panel' "$BACKUP" 2>/dev/null | sort -V | tail -1 || true)}"
$SUDO install -m 0755 "$NEW" "$TMP"
$SUDO tar -czf "$DATA_BACKUP" auths data config.json
$SUDO chmod 600 "$DATA_BACKUP"
$SUDO tar -tzf "$DATA_BACKUP" >/dev/null
log "已备份二进制 ${BIN} → ${BACKUP}，数据 → ${DATA_BACKUP}"

rollback() {
  log "开始回滚到 ${BACKUP}（version=${ROLLBACK_VER:-unknown}）"
  $SUDO install -m 0755 "$BACKUP" "$TMP"
  $SUDO mv -f "$TMP" "$BIN"
  local restart_ok=0 attempt
  for attempt in 1 2 3; do
    if $SUDO systemctl restart "$SERVICE"; then
      restart_ok=1
      break
    fi
    sleep 2
  done
  if [[ "$restart_ok" != "1" ]]; then
    log "回滚重启失败，未确认旧二进制接管；请人工介入"
    finish "ROLLBACK_FAILED at $(date '+%F %T') log=${LOG}"
    exit 1
  fi
  # 旧版（如生产 1.38.1）可能没有 X-Version；回滚健康检查只要求
  # X-Service + 200，不能因为缺少新版本才有的响应头把正常回滚误判为失败。
  local rollback_health=0
  local deadline=$(( $(date +%s) + HEALTH_TIMEOUT ))
  while true; do
    if health_service_ok; then
      rollback_health=1
      break
    fi
    if (( $(date +%s) >= deadline )); then
      break
    fi
    sleep 2
  done
  if $SUDO systemctl is-active --quiet "$SERVICE" && [[ "$rollback_health" == "1" ]]; then
    log "回滚后服务已恢复"
    finish "ROLLED_BACK at $(date '+%F %T') log=${LOG}"
  else
    log "回滚后健康检查仍失败，请人工介入"
    finish "ROLLBACK_FAILED at $(date '+%F %T') log=${LOG}"
  fi
  exit 1
}

log "原子替换 ${BIN}"
$SUDO mv -f "$TMP" "$BIN"
log "重启 ${SERVICE}"
$SUDO systemctl restart "$SERVICE" || rollback

log "健康检查 ${HEALTH_URL}（最多 ${HEALTH_TIMEOUT}s）"
deadline=$(( $(date +%s) + HEALTH_TIMEOUT ))
until health_ok; do
  (( $(date +%s) >= deadline )) && { log "健康检查超时"; rollback; }
  sleep 2
done
verify_auth || { log "鉴权烟测失败"; rollback; }
log "部署成功：${VER}"
finish "SUCCESS version=${VER} at $(date '+%F %T') log=${LOG}"
