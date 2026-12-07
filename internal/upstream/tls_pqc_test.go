package upstream

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"testing"
	"time"
)

// TestDefaultTLSClientNegotiatesX25519MLKEM768 钉住一个容易被忽略的事实：
// Go 的 crypto/tls 默认曲线（含 tlsmlkem 开关）由 go.mod 的 go 指令决定。
// 只升级编译器、把 go 指令留在 1.22，默认不会提供 X25519MLKEM768；这条测试
// 用“服务端只接受 hybrid”强制暴露回归。
func TestDefaultTLSClientNegotiatesX25519MLKEM768(t *testing.T) {
	cert := testTLSCertificate(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates:     []tls.Certificate{cert},
		MinVersion:       tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	serverErr := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer conn.Close()
		serverErr <- conn.(*tls.Conn).Handshake()
	}()

	client, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
		InsecureSkipVerify: true, // 测试自签证书；只验证密钥交换
		MinVersion:         tls.VersionTLS13,
	})
	if err != nil {
		t.Fatalf("client handshake failed（go 指令是否 <1.24 或设置了 GODEBUG=tlsmlkem=0？）: %v", err)
	}
	defer client.Close()

	state := client.ConnectionState()
	if state.CurveID != tls.X25519MLKEM768 {
		t.Fatalf("negotiated curve=%v want %v", state.CurveID, tls.X25519MLKEM768)
	}
	select {
	case err := <-serverErr:
		if err != nil {
			t.Fatalf("server handshake: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server handshake did not finish")
	}
}

func testTLSCertificate(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "localhost"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  key,
	}
}
