// diag.go 不依赖配置文件的诊断子命令：
//
//	-hash-password  从 stdin 读控制台密码，输出 PBKDF2 哈希（恢复/预配置用）
//	-tls-probe      连接 host:port，打印 TLS 版本/密钥交换/证书链（验证 PQC 现状）
package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/linguo2625469/workbuddy2api-panel/internal/panelauth"
)

func runHashPassword() {
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(os.Stderr, "hash-password: 读取标准输入失败:", err)
		os.Exit(1)
	}
	password := strings.TrimRight(line, "\r\n")
	if n := utf8.RuneCountInString(password); n < panelauth.MinPasswordLen || n > panelauth.MaxPasswordLen {
		fmt.Fprintf(os.Stderr, "hash-password: 密码长度必须在 %d-%d 字符之间\n", panelauth.MinPasswordLen, panelauth.MaxPasswordLen)
		os.Exit(1)
	}
	hash, err := panelauth.Hash(password)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hash-password:", err)
		os.Exit(1)
	}
	fmt.Println(hash)
}

func runTLSProbe(target string, insecure bool) {
	addr := strings.TrimSpace(target)
	if addr == "" {
		fmt.Fprintln(os.Stderr, "tls-probe: 需要 host:port")
		os.Exit(1)
	}
	host := addr
	if _, _, err := net.SplitHostPort(addr); err != nil {
		host = strings.Trim(addr, "[]")
		addr = net.JoinHostPort(host, "443")
	} else if h, _, err := net.SplitHostPort(addr); err == nil {
		host = strings.Trim(h, "[]")
	}

	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{
		ServerName:         host,
		InsecureSkipVerify: insecure, // 显式诊断开关；默认仍校验证书
		MinVersion:         tls.VersionTLS12,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "tls-probe %s: %v\n", addr, err)
		os.Exit(1)
	}
	defer conn.Close()

	state := conn.ConnectionState()
	fmt.Printf("target=%s protocol=%s cipher=%s group=%s\n",
		addr, tls.VersionName(state.Version), tls.CipherSuiteName(state.CipherSuite), state.CurveID)
	if insecure {
		fmt.Println("verify=skipped（-tls-probe-insecure）")
	} else {
		fmt.Println("verify=ok")
	}
	for i, cert := range state.PeerCertificates {
		fmt.Printf("cert[%d] subject=%q issuer=%q key=%s sig=%s not_before=%s not_after=%s\n",
			i, cert.Subject.String(), cert.Issuer.String(), publicKeyDescription(cert.PublicKey),
			cert.SignatureAlgorithm.String(),
			cert.NotBefore.UTC().Format(time.RFC3339),
			cert.NotAfter.UTC().Format(time.RFC3339))
	}
}

func publicKeyDescription(pub any) string {
	switch k := pub.(type) {
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA %d", k.N.BitLen())
	case *ecdsa.PublicKey:
		return fmt.Sprintf("ECDSA P-%d", k.Curve.Params().BitSize)
	case ed25519.PublicKey:
		return "Ed25519"
	default:
		return fmt.Sprintf("%T", pub)
	}
}
