# 2026-12 密码学事件与项目应对（快照）

- **日期**：2026-12-07
- **性质**：事件快照 + 当时的决策记录。不是长期规范；现行行为以代码、`README.md`、`docs/configuration.md` 为准。
- **重要迁移版本**：`1.38.0-panel`（控制台凭据与网关 `api_key` 解耦）。升级/回滚步骤见 [releases.md](releases.md#重要迁移版本1380-panel控制台凭据解耦)。
- **复查**：2027-02（证书续期 / Chrome P-256 CA 截止前）、2027-H1（上游与 EdgeOne 的 PQC 支持）。

## 1. 发生了什么

| 时间 | 事件 |
|---|---|
| 2026-12-01/02 | NSA 发布《Immediate Actions to Push Toward PQC》；ONCD / NSA / CISA 联合声明称，前沿 AI 公司私下报告了“影响部分在用密码系统”的发现。同日 Amazon、Anthropic、Apple、Cloudflare、Google、Microsoft、OpenAI、Oracle 支持加速 PQC 迁移 |
| 2026-12-03 | Chrome 宣布 2027-03-15 起不再信任 **CA 密钥为 ECDSA P-256** 的证书链；Let's Encrypt、Cloudflare 同日调整 PQC/证书计划 |
| 2026-12-05 | OpenAI 与 Anthropic 联合声明：未发布模型在测试中发现“底层数学、且一直存在”的弱点，已报告美国政府；不影响 NIST PQC 标准，不构成即时广泛威胁；自身 2027 年上半年完成迁移 |
| 2026-12-07 | 新华社/路透报道 NSA 正考虑限制 AI 辅助密码研究（背景信息） |

**已确认**：政府/浏览器/大厂在加速 PQC 迁移；Chrome 有明确的 P-256 CA 时间点。

**未确认**：没有任何公开的攻击论文、复现或算法名。NSA 明确说“不构成即时和广泛威胁”。Filippo Valsorda 的“P-256 / X25519 / Ed25519 可能被削弱、RSA/P-384 是过渡”是**对 advisory 清单的推断**，不是官方“P-256 已破”的结论。

**行动原则**：不恐慌、不全量换号/重登；先把工具链、证书、凭据边界和可观测性做对。

## 2. 项目实测（2026-12-07）

| 链路 / 组件 | 结果 | 结论 |
|---|---|---|
| 生产二进制 | `go1.22.5` | Go 1.22 已 EOL，拿不到 2025–2026 的 `crypto/tls`、`crypto/x509` 修复 |
| `go.mod` | `go 1.22.5` | 只换编译器不够：`go` 指令决定 `tlsmlkem` 等默认值 |
| 上游 TLS | 腾讯系上游均 TLS 1.3，但只开 `X25519MLKEM768` 时握手失败 | 上游不支持 hybrid，短期改不了 |
| 公网入口 | EdgeOne 443：TLS 1.3 + X25519；指定 hybrid 失败 | 公网入口 classical；腾讯路线图把 EdgeOne/CLB PQC 排在 2027 |
| 源站 | nginx 1.28.3 / OpenSSL 3.5.5，默认协商 `X25519MLKEM768` | 源站已具备 hybrid 能力，但公网流量先到 EdgeOne |
| 源站证书 | 叶子 ECDSA P-256，CA 链 P-384，2027-02-27 到期 | 链中无 P-256 CA key，不触发 Chrome 3 月规则；叶子仍建议换 P-384/RSA 3072 |
| 公网证书 | RSA 2048 叶子 / RSA 4096 中间 | 不受 P-256 CA 规则影响 |
| 面板鉴权（改造前） | `api_key` 同时用于网关和面板；浏览器存 `localStorage`；配置接口回显 `api_key` | 持有 API key 即可改配置/删账号；轮换 key 会踢掉控制台 |

## 3. 本次决策

1. **Go 1.27.4 + `go` 指令 1.27.4**：默认客户端可协商 `X25519MLKEM768`；用 `internal/upstream/tls_pqc_test.go` 钉住，防止 `go` 指令被改回 1.22 或 `GODEBUG=tlsmlkem=0`。
2. **不强制 PQ-only**：上游和 EdgeOne 不支持，强制会断链；`-tls-probe` 持续验证，等厂商升级。
3. **证书**：当前链无 P-256 CA；叶子在 2027-02-27 前换 P-384（退路 RSA 3072）。
4. **控制台与 api_key 解耦**：独立控制台密码 + PBKDF2 + HttpOnly 会话 + CSRF + 登录限流；`password` 模式下 `api_key` 不能进控制台；配置接口不再回显 key。
5. **迁移**：`legacy_api_key` 只作迁移/逃生；生产发布当天用原 `api_key` 登录一次，在「控制台安全」设置独立密码，之后 `api_key` 只用于网关。

## 4. 残余风险

- **网关 ↔ 腾讯上游**、**浏览器 ↔ EdgeOne** 两段仍是 classical；harvest-now-decrypt-later 风险由厂商路线图决定，代码无法单方面修复。管理面可评估 ZeroTier/直连源站（源站已支持 hybrid），但涉及网络暴露，需单独审批。
- **源站叶子 P-256**：Chrome 只卡 CA key，当前不会被拦；按更严格建议在续期时换掉。
- **`auths/` 明文 token**：仍为 0600 明文；后续可评估 AES-256-GCM + 外部 master key，涉及登录/签到/所有读取路径，单独排期。
- **会话内存态**：重启即退出；这是为了少一份落盘凭据。
- **PQC 认证**：ML-DSA 证书/上游支持尚未落地；本次只做 key exchange 能力与迁移准备。

## 5. 参考

- [NSA 新闻稿](https://www.nsa.gov/Press-Room/Press-Releases-Statements/Press-Release-View/Article/4662430/nsa-advises-immediate-transition-to-post-quantum-cryptography-to-protect-nation/)
- [CISA 联合声明](https://www.cisa.gov/news-events/news/joint-statement-recent-advances-cryptographic-and-cybersecurity-capabilities)
- [Chrome：Keeping HTTPS Connections Safe](https://blog.google/security/keeping-https-connections-safe-in-chrome/)
- [Filippo Valsorda：What to Make of the NSA Advisory](https://words.filippo.io/nsa-advisory/)
- [tldrTLS：December 2026 warnings](https://tldrtls.com/december-2026-advisory/)
- [腾讯云 PQC 迁移路线图](https://pqc.tencent.com/zh/articles/tencent-cloud-pqc-migration-roadmap)
- [Go 1.27 Release Notes](https://go.dev/doc/go1.27)
- [Go issue #76677：go 指令决定 tlsmlkem 默认值](https://github.com/golang/go/issues/76677)
