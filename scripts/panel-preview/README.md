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
- 预览服务会临时注入 `/__preview/check.js`，只用于截图自检，不改产品文件。

## 截图与自检

```powershell
node scripts/panel-preview/shoot.mjs
node scripts/panel-preview/shoot.mjs --baseline
```

默认写入 `scripts/panel-preview/out/`，`--baseline` 写入 `out/baseline/`。会生成 6 档视口 × 浅色/深色 × 7 个页面共 84 张 PNG，以及 `report.json`。脚本自动启动并关闭预览服务，自动寻找 Edge；也可以用 `CHROME` 环境变量指定浏览器。截图通过 CDP 精确校准视口，需要 Node 22+ 的内置 `WebSocket`。

`report.json` 记录横向溢出、越界元素、无文本且无 `aria-label` 的按钮和页面错误；有失败时命令返回非零。`out/` 不进仓库。

浏览器默认启用沙箱；仅在 root 容器等确需关闭的场景显式设置 `PREVIEW_NO_SANDBOX=1`。

**数据全部为合成数据。** 账号、UID、昵称、密钥、配置和日志都只是界面演示，不对应任何真实用户或服务。

## legacy 规则使用率

```powershell
node scripts/panel-preview/legacy-usage.mjs
```

只读扫描 `legacy.css` / `legacy-mobile.css`，列出类名和 id 在 v8 HTML/JS 中完全找不到的规则候选；不会自动删除，动态拼接的类名需要人工复核。
