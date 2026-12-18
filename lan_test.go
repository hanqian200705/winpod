package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseModeAcceptsLAN(t *testing.T) {
	for _, raw := range []string{"lan", "LAN", " lan "} {
		mode, err := parseMode(raw)
		if err != nil {
			t.Fatalf("parseMode(%q) returned error: %v", raw, err)
		}
		if mode != modeLan {
			t.Fatalf("parseMode(%q) = %q, want %q", raw, mode, modeLan)
		}
	}
	_, err := parseMode("local")
	if err == nil {
		t.Fatal("parseMode accepted an unknown mode")
	}
	if !strings.Contains(err.Error(), modeLan) {
		t.Fatalf("parseMode error %q should mention the lan mode", err)
	}
}

func TestLanBaseURL(t *testing.T) {
	loopback := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8765}
	if got := lanBaseURL("http", loopback, ""); got != "http://127.0.0.1:8765" {
		t.Fatalf("loopback base URL = %q", got)
	}
	if got := lanBaseURL("https", loopback, "https://winpod.lan:9443/"); got != "https://winpod.lan:9443" {
		t.Fatalf("override base URL = %q", got)
	}
	// A wildcard listener must advertise a reachable host, not 0.0.0.0.
	wildcard := &net.TCPAddr{IP: net.IPv4zero, Port: 8765}
	got := lanBaseURL("http", wildcard, "")
	if strings.Contains(got, "0.0.0.0") {
		t.Fatalf("wildcard base URL advertised 0.0.0.0: %q", got)
	}
	if !strings.HasPrefix(got, "http://") || !strings.HasSuffix(got, ":8765") {
		t.Fatalf("unexpected wildcard base URL %q", got)
	}
}

func TestListenLANPlain(t *testing.T) {
	t.Setenv("WINPOD_LAN_ADDR", "127.0.0.1:0")
	t.Setenv("WINPOD_LAN_CERT", "")
	t.Setenv("WINPOD_LAN_KEY", "")
	t.Setenv("WINPOD_LAN_URL", "")
	ln, base, err := listenLAN()
	if err != nil {
		t.Fatalf("listenLAN: %v", err)
	}
	defer ln.Close()
	if !strings.HasPrefix(base, "http://127.0.0.1:") {
		t.Fatalf("base URL = %q, want http://127.0.0.1:<port>", base)
	}
	addr := strings.TrimPrefix(base, "http://")
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dialing LAN listener: %v", err)
	}
	_ = conn.Close()
}

func TestListenLANTLS(t *testing.T) {
	certFile, keyFile := writeTestCert(t)
	t.Setenv("WINPOD_LAN_ADDR", "127.0.0.1:0")
	t.Setenv("WINPOD_LAN_CERT", certFile)
	t.Setenv("WINPOD_LAN_KEY", keyFile)
	t.Setenv("WINPOD_LAN_URL", "")
	ln, base, err := listenLAN()
	if err != nil {
		t.Fatalf("listenLAN: %v", err)
	}
	defer ln.Close()
	if !strings.HasPrefix(base, "https://127.0.0.1:") {
		t.Fatalf("base URL = %q, want https://127.0.0.1:<port>", base)
	}
	accepted := make(chan error, 1)
	go func() {
		c, aerr := ln.Accept()
		if aerr != nil {
			accepted <- aerr
			return
		}
		defer c.Close()
		accepted <- c.(*tls.Conn).Handshake()
	}()
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp",
		strings.TrimPrefix(base, "https://"), &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("TLS dialing LAN listener: %v", err)
	}
	_ = conn.Close()
	if err := <-accepted; err != nil {
		t.Fatalf("server-side TLS handshake: %v", err)
	}
}

func TestListenLANConfigErrors(t *testing.T) {
	t.Setenv("WINPOD_LAN_ADDR", "127.0.0.1:0")
	t.Setenv("WINPOD_LAN_URL", "")
	t.Setenv("WINPOD_LAN_CERT", "only-cert")
	t.Setenv("WINPOD_LAN_KEY", "")
	if _, _, err := listenLAN(); err == nil {
		t.Fatal("listenLAN accepted a cert without a key")
	}
	t.Setenv("WINPOD_LAN_CERT", "")
	t.Setenv("WINPOD_LAN_URL", "ftp://winpod.lan")
	if _, _, err := listenLAN(); err == nil {
		t.Fatal("listenLAN accepted a non-http(s) WINPOD_LAN_URL")
	}
}

// writeTestCert generates a throwaway self-signed certificate for the TLS
// listener test.
func writeTestCert(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "winpod-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}
