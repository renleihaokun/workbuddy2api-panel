#!/usr/bin/env python3
"""按小时/日、上游模型、请求模型或账号汇总请求归档的 TPS。

只读脚本：扫描 data/request-logs/*.jsonl，不写文件、不改数据。
只统计 /v1/chat/completions 与历史归档里的 /v1/responses；默认只算 TTFB>0 的流式请求。
TPS 口径与网关 internal/tokrate 一致：TTFB>0 且 total-ttfb>=min_gen_ms
时用生成窗口，否则退回端到端耗时。

网关已不再提供 POST /v1/responses（协议转换交给用户自己的网关），不会再产生
新事件；保留该路径是为了让留存期内的历史窗口与移除前的口径逐值可比，与
internal/reqlog 的 isUpstreamPath 保持一致。留存期过后自然归零。

示例：
  python3 scripts/tps-report.py --dir data/request-logs \
    --from 2026-11-26 --to 2026-12-03 --bucket hour
  python3 scripts/tps-report.py --dir data/request-logs \
    --from 2026-12-01 --mismatch --by pair
"""

import argparse
import datetime as dt
import glob
import json
import os
import re
import statistics
import sys
from collections import defaultdict

LOCAL_TZ = dt.datetime.now().astimezone().tzinfo
CHECKPOINT = re.compile(r"-\d{4,}$")
# chat 补全与历史归档里的 /v1/responses 都复用 chatStat，会带 upstream_model；
# 搜索路径没有。/v1/responses 仅为读历史归档而保留（网关已不再提供该端点）。
UPSTREAM_PATHS = {"/v1/chat/completions", "/v1/responses"}
# Python 3.10 的 fromisoformat 不认 9 位纳秒和 Z；先归一化再解析。
ISO_RE = re.compile(
    r"^(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2}:\d{2})"
    r"(?:\.(\d+))?(Z|[+-]\d{2}:?\d{2})?$"
)


def parse_iso(value):
    if not value:
        return None
    value = value.strip()
    match = ISO_RE.match(value)
    if not match:
        try:
            return dt.datetime.fromisoformat(value.replace("Z", "+00:00"))
        except (TypeError, ValueError):
            return None
    date, clock, frac, tz = match.groups()
    text = date + "T" + clock
    if frac:
        text += "." + frac[:6].ljust(6, "0")
    if tz:
        text += "+00:00" if tz == "Z" else tz
    try:
        return dt.datetime.fromisoformat(text)
    except ValueError:
        return None


def norm_model(s: str) -> str:
    s = (s or "").strip().lower()
    for p in ("cn:", "cn/", "global:", "global/"):
        if s.startswith(p):
            s = s[len(p):]
            break
    s = s.replace("_", "-").replace(".", "-")
    while "--" in s:
        s = s.replace("--", "-")
    s = CHECKPOINT.sub("", s)
    return s.strip("-")


def is_mismatch(event: dict) -> bool:
    req = str(event.get("model") or "")
    actual = str(event.get("upstream_model") or "")
    return bool(req and actual and norm_model(req) != norm_model(actual))


def parse_bound(value: str, end: bool = False):
    if not value:
        return None
    value = value.strip()
    if len(value) == 10:
        # date-only：--to 含当天，加一天做右开区间。
        parsed = dt.datetime.strptime(value, "%Y-%m-%d")
        if end:
            parsed += dt.timedelta(days=1)
    else:
        parsed = parse_iso(value)
        if parsed is None:
            raise SystemExit("无法解析时间：%s" % value)
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=LOCAL_TZ)
    return parsed


def parse_event_time(value: str):
    parsed = parse_iso(value)
    if parsed is None:
        return None
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=LOCAL_TZ)
    return parsed


def bucket_key(when: dt.datetime, bucket: str) -> str:
    return when.strftime("%Y-%m-%dT%H" if bucket == "hour" else "%Y-%m-%d")


def tps(event: dict, min_gen_ms: int):
    tokens = int(event.get("completion_tokens") or 0)
    duration = int(event.get("duration_ms") or 0)
    ttfb = int(event.get("ttfb_ms") or 0)
    if tokens <= 0 or duration <= 0:
        return None
    gen = duration
    if ttfb > 0:
        remain = duration - ttfb
        if remain >= min_gen_ms:
            gen = remain
    if gen <= 0:
        return None
    return tokens * 1000.0 / gen


def pct(values, p):
    if not values:
        return 0.0
    ordered = sorted(values)
    idx = int(round((len(ordered) - 1) * p))
    idx = max(0, min(len(ordered) - 1, idx))
    return ordered[idx]


def group_key(event: dict, by: str) -> str:
    if by == "account":
        return str(event.get("account") or "unknown")
    if by == "requested":
        return str(event.get("model") or "unknown")
    if by == "pair":
        return "%s -> %s" % (event.get("model") or "unknown", event.get("upstream_model") or "unknown")
    return str(event.get("upstream_model") or "unknown")


def load_events(args):
    paths = sorted(glob.glob(os.path.join(args.dir, "requests-*.jsonl")))
    if not paths:
        raise SystemExit("没有找到 %s/requests-*.jsonl" % args.dir)
    start = parse_bound(args.start)
    end = parse_bound(args.end, end=True)
    out = []
    for path in paths:
        with open(path, encoding="utf-8") as fh:
            for line in fh:
                line = line.strip()
                if not line:
                    continue
                try:
                    event = json.loads(line)
                except json.JSONDecodeError:
                    continue
                if event.get("path") not in UPSTREAM_PATHS:
                    continue
                if event.get("status") != 200 or not event.get("ok"):
                    continue
                when = parse_event_time(event.get("time"))
                if when is None:
                    continue
                if start and when < start:
                    continue
                if end and when >= end:
                    continue
                if int(event.get("completion_tokens") or 0) < args.min_tokens:
                    continue
                if not args.include_sync and int(event.get("ttfb_ms") or 0) <= 0:
                    continue
                if args.mismatch and not is_mismatch(event):
                    continue
                event["_when"] = when
                out.append(event)
    return out


def main():
    parser = argparse.ArgumentParser(description="按上游模型/请求模型/账号汇总 TPS")
    parser.add_argument("--dir", default="data/request-logs", help="请求归档目录")
    parser.add_argument("--from", dest="start", default="", help="起始时间（YYYY-MM-DD 或 RFC3339）")
    parser.add_argument("--to", dest="end", default="", help="结束时间（YYYY-MM-DD 或 RFC3339，含当天）")
    parser.add_argument("--bucket", choices=("hour", "day"), default="hour")
    parser.add_argument("--by", choices=("upstream", "requested", "pair", "account"), default="upstream")
    parser.add_argument("--mismatch", action="store_true", help="只统计请求模型 != 实际模型")
    parser.add_argument("--include-sync", action="store_true", help="把非流式请求也计入 TPS（默认只算 TTFB>0 的流式）")
    parser.add_argument("--min-tokens", type=int, default=100, help="最少 completion_tokens（默认 100）")
    parser.add_argument("--min-gen-ms", type=int, default=200, help="可信生成窗口下限（默认 200ms）")
    args = parser.parse_args()

    events = load_events(args)
    if not events:
        raise SystemExit("窗口内没有符合条件的请求")

    total = len(events)
    labeled = sum(1 for e in events if e.get("upstream_model"))
    economy = sum(1 for e in events if "economy" in str(e.get("upstream_model") or "").lower())
    unknown = total - labeled
    mismatch = sum(1 for e in events if is_mismatch(e))

    groups = defaultdict(list)
    ttfb_by_group = defaultdict(list)
    for event in events:
        key = (bucket_key(event["_when"], args.bucket), group_key(event, args.by))
        value = tps(event, args.min_gen_ms)
        if value is not None:
            groups[key].append(value)
        ttfb = int(event.get("ttfb_ms") or 0)
        if ttfb > 0:
            ttfb_by_group[key].append(ttfb)

    scope = "请求（chat，含非流式）" if args.include_sync else "流式请求（chat，TTFB>0）"
    print("## TPS 报告")
    print()
    print(
        "窗口内 %d 条%s；有上游模型标注 %d 条（%.1f%%），其中 economy %d 条（%.1f%%）；"
        "不一致 %d 条（%.1f%%）；未标注 %d 条。"
        % (total, scope, labeled, 100.0 * labeled / total, economy, 100.0 * economy / total,
           mismatch, 100.0 * mismatch / total, unknown)
    )
    print()
    label = {"upstream": "上游模型", "requested": "请求模型", "pair": "请求 → 实际", "account": "账号"}[args.by]
    print("| %s | %s | 请求 | 中位 TPS | p10 | p90 | 慢档<90 | TTFB 中位 |" % ("时间桶", label))
    print("|---|---|---:|---:|---:|---:|---:|---:|")
    for key in sorted(groups):
        bucket, group = key
        values = groups[key]
        ttfb_values = ttfb_by_group.get(key, [])
        slow = sum(1 for v in values if v < 90)
        slow_pct = (100.0 * slow / len(values)) if values else 0.0
        median = statistics.median(values) if values else 0.0
        print(
            "| %s | %s | %d | %.1f | %.1f | %.1f | %.1f%% | %s |"
            % (
                bucket,
                group,
                len(values),
                median,
                pct(values, 0.10),
                pct(values, 0.90),
                slow_pct,
                ("%dms" % statistics.median(ttfb_values)) if ttfb_values else "—",
            )
        )


if __name__ == "__main__":
    try:
        main()
    except BrokenPipeError:
        sys.exit(0)
