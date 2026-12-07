module github.com/linguo2625469/workbuddy2api-panel

go 1.27.4

// go 指令同时决定 crypto/tls 的 GODEBUG 默认值（例如 tlsmlkem）。
// 只升级编译器、把这里留在 1.22，会让 X25519MLKEM768 继续默认关闭；
// 改动时同步 Dockerfile / CI，并用 internal/upstream 的 PQC 回归测试验证。

require github.com/redis/go-redis/v9 v9.18.0

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dgryski/go-rendezvous v0.0.0-20200823014737-9f7001d12a5f // indirect
	go.uber.org/atomic v1.11.0 // indirect
)
