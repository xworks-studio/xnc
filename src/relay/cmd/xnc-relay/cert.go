// cert.go — 身份密钥、relay ID 持久化、WT 自签证书热轮转与注册端点构造。
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sync"
	"time"

	"xnc/proto"
	"xnc/rtv"
)

func loadOrCreateIdentity(dir string) ed25519.PrivateKey {
	path := filepath.Join(dir, "identity.json")
	if b, err := os.ReadFile(path); err == nil {
		var id struct {
			PrivateKey string `json:"privateKey"`
		}
		if json.Unmarshal(b, &id) == nil {
			if raw, err := hex.DecodeString(id.PrivateKey); err == nil && len(raw) == ed25519.PrivateKeySize {
				return ed25519.PrivateKey(raw)
			}
		}
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		log.Error("identity keygen", "err", err)
		os.Exit(1)
	}
	b, _ := json.Marshal(map[string]string{
		"privateKey": hex.EncodeToString(priv),
		"publicKey":  hex.EncodeToString(priv.Public().(ed25519.PublicKey)),
	})
	if err := os.WriteFile(path, b, 0o600); err != nil {
		log.Error("identity persist", "err", err)
		os.Exit(1)
	}
	log.Info("identity generated", "path", path)
	return priv
}

func loadRelayID(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "relay.json"))
	if err != nil {
		return ""
	}
	var v struct {
		RelayID string `json:"relayId"`
	}
	_ = json.Unmarshal(b, &v)
	return v.RelayID
}

func saveRelayID(dir, id string) {
	b, _ := json.Marshal(map[string]string{"relayId": id})
	_ = os.WriteFile(filepath.Join(dir, "relay.json"), b, 0o600)
}

// certRenewBefore 到期前的重签阈值：7 天有效期的第 6 天起看护即可换新。
const certRenewBefore = 24 * time.Hour

// certWatchInterval 看护巡检周期。
const certWatchInterval = 30 * time.Minute

// certManager WT 自签证书的进程内持有与热轮转。
type certManager struct {
	mu      sync.RWMutex
	cert    *tls.Certificate
	sha     string
	changed chan struct{}
	dir     string
}

// newCertManager 加载或生成证书并启动看护（启动期首次生成失败直接返回错误，
// 避免以空证书和空指纹对外注册）。
func newCertManager(ctx context.Context, dir string) (*certManager, error) {
	m := &certManager{dir: dir, changed: make(chan struct{})}
	certPath := filepath.Join(dir, "wt-cert.pem")
	keyPath := filepath.Join(dir, "wt-key.pem")
	if cert, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil {
		if leaf, err := x509.ParseCertificate(cert.Certificate[0]); err == nil &&
			time.Until(leaf.NotAfter) > certRenewBefore {
			sum := sha256.Sum256(cert.Certificate[0])
			log.Info("wt cert loaded", "notAfter", leaf.NotAfter.Format(time.RFC3339))
			m.cert = &cert
			m.sha = hex.EncodeToString(sum[:])
			go m.watch(ctx)
			return m, nil
		}
		log.Info("wt cert on disk expired or expiring soon; regenerating")
	}
	if err := m.rotate(); err != nil {
		return nil, err
	}
	go m.watch(ctx)
	return m, nil
}

func (m *certManager) watch(ctx context.Context) {
	t := time.NewTicker(certWatchInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if m.expiresIn() < certRenewBefore {
				if err := m.rotate(); err != nil {
					log.Error("wt cert rotate failed", "err", err)
				}
			}
		}
	}
}

func (m *certManager) expiresIn() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.cert == nil {
		return 0
	}
	leaf, err := x509.ParseCertificate(m.cert.Certificate[0])
	if err != nil {
		return 0
	}
	return time.Until(leaf.NotAfter)
}

func (m *certManager) rotate() error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("cert keygen: %w", err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().Unix()),
		Subject:      pkix.Name{CommonName: "xnc-relay"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(7 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return fmt.Errorf("cert create: %w", err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	certPath := filepath.Join(m.dir, "wt-cert.pem")
	keyPath := filepath.Join(m.dir, "wt-key.pem")
	if err := atomicWrite(certPath+".tmp", certPEM); err != nil {
		return fmt.Errorf("cert write: %w", err)
	}
	if err := atomicWrite(keyPath+".tmp", keyPEM); err != nil {
		return fmt.Errorf("key write: %w", err)
	}
	if err := os.Rename(certPath+".tmp", certPath); err != nil {
		return fmt.Errorf("cert rename: %w", err)
	}
	if err := os.Rename(keyPath+".tmp", keyPath); err != nil {
		return fmt.Errorf("key rename: %w", err)
	}

	sum := sha256.Sum256(der)
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	m.mu.Lock()
	m.cert = &cert
	m.sha = hex.EncodeToString(sum[:])
	close(m.changed)
	m.changed = make(chan struct{})
	m.mu.Unlock()
	log.Info("wt cert generated", "notAfter", tpl.NotAfter.Format(time.RFC3339),
		"sha256", hex.EncodeToString(sum[:])[:16])
	return nil
}

func atomicWrite(path string, b []byte) error {
	return os.WriteFile(path, b, 0o600)
}

func (m *certManager) SHA() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sha
}

func (m *certManager) Changed() <-chan struct{} {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.changed
}

func (m *certManager) provider() func([]string) *tls.Config {
	return func(alpn []string) *tls.Config {
		return &tls.Config{
			NextProtos: alpn,
			MinVersion: tls.VersionTLS13,
			GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
				m.mu.RLock()
				defer m.mu.RUnlock()
				if m.cert == nil {
					return nil, fmt.Errorf("wt cert not ready")
				}
				return m.cert, nil
			},
		}
	}
}

// endpointConfig 注册端点构造（纯函数，便于单测覆盖候选顺序语义）。
type endpointConfig struct {
	publicHost  string
	wtPort      int
	hostPort    int
	wsPort      int
	sessionHost string
	sessionPort int
	httpLeg     bool
	certSHA     func() string
}

func (c endpointConfig) build() []proto.EndpointDesc {
	eps := []proto.EndpointDesc{
		{Transport: "wt", Host: c.publicHost, Port: c.wtPort, Path: "/wt", CertSHA256: c.certSHA()},
		{Transport: "quic", Host: c.publicHost, Port: c.hostPort, ALPN: rtv.HostALPN},
	}
	if !c.httpLeg {
		return eps
	}
	if c.sessionHost != "" {
		eps = append(eps, proto.EndpointDesc{
			Transport: "ws", Host: c.sessionHost, Port: c.wsPort, Path: "/ws",
		})
	}
	eps = append(eps, proto.EndpointDesc{
		Transport: "ws", Host: c.publicHost, Port: c.wsPort, Path: "/ws",
	})
	if c.sessionHost != "" {
		eps = append(eps, proto.EndpointDesc{
			Transport: "sdata", Host: c.sessionHost, Port: c.sessionPort,
		})
	}
	return eps
}
