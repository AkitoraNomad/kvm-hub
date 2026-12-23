package transport

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// EnsureSelfSignedTLS loads or generates a persistent self-signed ECDSA P-256
// certificate covering localhost and all current local IP addresses. If the
// host gained a new IP (e.g. WireGuard or hotspot IP) not present in the cached
// certificate's SANs, the certificate is regenerated automatically.
func EnsureSelfSignedTLS(dir string) (tls.Certificate, string, error) {
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			dir = filepath.Join(home, ".local", "share", "kvm-node", "tls")
		} else {
			dir = filepath.Join(os.TempDir(), "kvm-node-tls")
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return tls.Certificate{}, "", fmt.Errorf("create tls dir %s: %w", dir, err)
	}
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")

	ips, dnsNames := localSANs()
	if pair, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil {
		if len(pair.Certificate) > 0 {
			if leaf, perr := x509.ParseCertificate(pair.Certificate[0]); perr == nil {
				if time.Now().Add(30*24*time.Hour).Before(leaf.NotAfter) && certCoversIPs(leaf, ips) {
					return pair, certPath, nil
				}
			}
		}
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, "", err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "kvm-node",
			Organization: []string{"KVM-Hub"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IPAddresses:           ips,
		DNSNames:              dnsNames,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return tls.Certificate{}, "", err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	return pair, certPath, nil
}

func localSANs() ([]net.IP, []string) {
	ips := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	seenIP := map[string]bool{"127.0.0.1": true, "::1": true}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP == nil || ipNet.IP.IsLinkLocalUnicast() || ipNet.IP.IsLinkLocalMulticast() {
				continue
			}
			ip := ipNet.IP
			if v4 := ip.To4(); v4 != nil {
				ip = v4
			}
			s := ip.String()
			if !seenIP[s] {
				seenIP[s] = true
				ips = append(ips, ip)
			}
		}
	}
	dnsNames := []string{"localhost"}
	if host, err := os.Hostname(); err == nil && host != "" && host != "localhost" {
		dnsNames = append(dnsNames, host, host+".local")
	}
	return ips, dnsNames
}

func certCoversIPs(leaf *x509.Certificate, want []net.IP) bool {
	have := make(map[string]bool, len(leaf.IPAddresses))
	for _, ip := range leaf.IPAddresses {
		if v4 := ip.To4(); v4 != nil {
			ip = v4
		}
		have[ip.String()] = true
	}
	for _, ip := range want {
		if !have[ip.String()] {
			return false
		}
	}
	return true
}
