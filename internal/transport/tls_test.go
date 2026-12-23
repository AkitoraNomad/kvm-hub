package transport

import (
	"crypto/x509"
	"net"
	"testing"
)

func TestEnsureSelfSignedTLS(t *testing.T) {
	dir := t.TempDir()
	cert1, path1, err := EnsureSelfSignedTLS(dir)
	if err != nil {
		t.Fatalf("first EnsureSelfSignedTLS failed: %v", err)
	}
	if len(cert1.Certificate) == 0 || path1 == "" {
		t.Fatal("expected certificate bytes and path")
	}
	leaf, err := x509.ParseCertificate(cert1.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if !certCoversIPs(leaf, []net.IP{net.ParseIP("127.0.0.1")}) {
		t.Fatal("expected cert SANs to cover 127.0.0.1")
	}

	// Second call reuses existing valid certificate
	cert2, _, err := EnsureSelfSignedTLS(dir)
	if err != nil {
		t.Fatalf("second EnsureSelfSignedTLS failed: %v", err)
	}
	leaf2, _ := x509.ParseCertificate(cert2.Certificate[0])
	if leaf.SerialNumber.Cmp(leaf2.SerialNumber) != 0 {
		t.Fatal("expected cached self-signed cert to be reused")
	}
}
