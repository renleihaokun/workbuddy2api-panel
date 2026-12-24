# 面板本地预览

用 Node 自带的 HTTP 服务预览 v7/v8 面板，不需要 Go、真实账号或网络。

```powershell
node scripts/panel-preview/server.mjs
```

打开 <http://127.0.0.1:7999/panel/>。

- 只监听 `127.0.0.1:7999`，可用 `PORT` 环境变量改端口。
- `/panel/api/<name>` 读取 `fixtures/<name 里的 / 换成 __>.json`。
- 未命中夹具时，GET 返回 `{}`，POST 返回 `{"ok":true,"message":"preview: ok"}`。
- 响应带与 `internal/panel/index.go` 一致的 CSP 和基础安全头。

**数据全部为合成数据。** 账号、UID、昵称、密钥、配置和日志都只是界面演示，不对应任何真实用户或服务。
