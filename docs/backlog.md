# 项目待办（Backlog）

- [x] 完善返回给客户端的状态码错误码。已完成：统一 OpenAI / Anthropic / DeepSeek 错误信封、`X-Request-Id`、稳定 `code` / `param` / `gateway_hint` / `Retry-After`，并修正模型级全池 `6004/6000` 返回 `429`、`11102/11158` 返回 `400 model_unavailable`。
- [x] 完善搜索端点并适配更多标准。已完成：`POST /v1/search/messages`（Anthropic Messages）、`POST /v1/search`（上游原文结构）、`POST /v1/tools/search`（DeepSeek Search），支持 CN→Global 自动回退、显式域禁用回退、未支持过滤参数显式报错，并将搜索用量接入面板。
- [x] 补齐上游网页抓取。已完成：`POST /v1/tools/fetch` 与 `POST /v1/fetch` 调用上游 `/agenttool/v1/webfetch`，输出 DeepSeek Fetch 形状 `{title, content}`；复用账号池、租约、token 刷新、错误冷却与 CN→Global 回退，`15021/15022` 目标域失败不罚号并可跨域重试。
