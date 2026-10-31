package ca

import (
	"bytes"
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
	"sync"
	"syscall"
	"testing"
	"time"
)

// writeCA writes a CA cert and key made from tmpl into dir.
func writeCA(t *testing.T, dir string, tmpl *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	must(t, os.WriteFile(filepath.Join(dir, "ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "ca-key.pem"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}), 0o600))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestCreateThenLoad(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	a, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.CertPEM()) == 0 || string(a.CertPEM()) != string(b.CertPEM()) {
		t.Fatal("cert PEM differs")
	}
}

func TestCertPEMIsCopy(t *testing.T) {
	c, err := LoadOrCreate(t.TempDir())
	must(t, err)
	p := c.CertPEM()
	p[0] = 'X'
	if bytes.Equal(p, c.CertPEM()) {
		t.Fatal("CertPEM returned the internal slice")
	}
}

func TestCAProperties(t *testing.T) {
	c, err := LoadOrCreate(t.TempDir())
	must(t, err)
	k, ok := c.cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || k.Curve != elliptic.P256() {
		t.Error("CA key is not ECDSA P-256")
	}
	if !c.cert.IsCA || !c.cert.MaxPathLenZero {
		t.Error("want IsCA and MaxPathLenZero")
	}
	if d := time.Until(c.cert.NotAfter); d < 9*365*24*time.Hour || d > 11*365*24*time.Hour {
		t.Errorf("validity left %v, want about 10 years", d)
	}
	leaf, err := c.IssueLeaf("github.com")
	must(t, err)
	if got := leaf.Leaf.ExtKeyUsage; len(got) != 1 || got[0] != x509.ExtKeyUsageServerAuth {
		t.Errorf("leaf ExtKeyUsage = %v", got)
	}
}

func TestModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	if _, err := LoadOrCreate(dir); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{
		dir:                              0o700,
		filepath.Join(dir, "ca-key.pem"): 0o600,
		filepath.Join(dir, "ca.pem"):     0o644,
	} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Mode().Perm(); got != want {
			t.Errorf("%s mode %o, want %o", path, got, want)
		}
	}
}

// The modes must not depend on the umask of the process. No t.Parallel,
// the umask is process wide.
func TestModesUnderStrictUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	dir := filepath.Join(t.TempDir(), "ca")
	_, err := LoadOrCreate(dir)
	must(t, err)
	for path, want := range map[string]os.FileMode{
		filepath.Join(dir, "ca-key.pem"): 0o600,
		filepath.Join(dir, "ca.pem"):     0o644,
	} {
		st, err := os.Stat(path)
		must(t, err)
		if got := st.Mode().Perm(); got != want {
			t.Errorf("%s mode %o, want %o", path, got, want)
		}
	}
}

func TestLoadFixesModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	_, err := LoadOrCreate(dir)
	must(t, err)
	must(t, os.Chmod(dir, 0o755))
	must(t, os.Chmod(filepath.Join(dir, "ca-key.pem"), 0o644))
	var w bytes.Buffer
	warnOut = &w
	defer func() { warnOut = os.Stderr }()
	_, err = LoadOrCreate(dir)
	must(t, err)
	for path, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, "ca-key.pem"): 0o600} {
		st, err := os.Stat(path)
		must(t, err)
		if st.Mode().Perm() != want {
			t.Errorf("%s mode %o, want %o", path, st.Mode().Perm(), want)
		}
	}
	if strings.Count(w.String(), "warning") != 2 {
		t.Errorf("warnings = %q", w.String())
	}
}

func TestMismatchedFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadOrCreate(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "ca-key.pem")); err != nil {
		t.Fatal(err)
	}
	_, err := LoadOrCreate(dir)
	if err == nil || !strings.Contains(err.Error(), "Delete both") {
		t.Fatalf("missing key: err = %v", err)
	}

	// Missing cert with the key present.
	dir = t.TempDir()
	_, err = LoadOrCreate(dir)
	must(t, err)
	must(t, os.Remove(filepath.Join(dir, "ca.pem")))
	if _, err := LoadOrCreate(dir); err == nil {
		t.Fatal("want error when cert is missing")
	}

	// Key from one CA, cert from another.
	a, b := t.TempDir(), t.TempDir()
	_, err = LoadOrCreate(a)
	must(t, err)
	_, err = LoadOrCreate(b)
	must(t, err)
	kb, err := os.ReadFile(filepath.Join(b, "ca-key.pem"))
	must(t, err)
	must(t, os.WriteFile(filepath.Join(a, "ca-key.pem"), kb, 0o600))
	if _, err := LoadOrCreate(a); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatch: err = %v", err)
	}
}

func TestBadPEM(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "ca.pem"), []byte("junk"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "ca-key.pem"), []byte("junk"), 0o600))
	if _, err := LoadOrCreate(dir); err == nil {
		t.Fatal("want error for bad PEM")
	}
}

func TestRefusesBadCA(t *testing.T) {
	now := time.Now()
	base := func() *x509.Certificate {
		return &x509.Certificate{
			SerialNumber:          big1,
			Subject:               pkix.Name{CommonName: "x"},
			NotBefore:             now.Add(-time.Hour),
			NotAfter:              now.Add(365 * 24 * time.Hour),
			KeyUsage:              x509.KeyUsageCertSign,
			BasicConstraintsValid: true,
			IsCA:                  true,
		}
	}
	notCA := base()
	notCA.IsCA = false
	expiring := base()
	expiring.NotAfter = now.Add(time.Hour)
	for name, tmpl := range map[string]*x509.Certificate{"not a CA": notCA, "expiring": expiring} {
		dir := t.TempDir()
		writeCA(t, dir, tmpl)
		_, err := LoadOrCreate(dir)
		if err == nil || !strings.Contains(err.Error(), "Delete both") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	dir := t.TempDir()
	writeCA(t, dir, base())
	if _, err := LoadOrCreate(dir); err != nil {
		t.Errorf("valid CA refused: %v", err)
	}
}

func TestLeafTrusted(t *testing.T) {
	c, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := c.IssueLeaf("github.com")
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(c.CertPEM()) {
		t.Fatal("bad CA PEM")
	}
	srv, cli := net.Pipe()
	go func() {
		s := tls.Server(srv, &tls.Config{Certificates: []tls.Certificate{*leaf}})
		_ = s.Handshake()
		s.Close()
	}()
	conn := tls.Client(cli, &tls.Config{RootCAs: pool, ServerName: "github.com"})
	defer conn.Close()
	if err := conn.Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}

	// A different host name must not verify.
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "api.github.com"}); err == nil {
		t.Fatal("leaf for github.com accepted api.github.com")
	}
}

func TestLeafIP(t *testing.T) {
	c, err := LoadOrCreate(t.TempDir())
	must(t, err)
	l, err := c.IssueLeaf("127.0.0.1")
	must(t, err)
	if len(l.Leaf.IPAddresses) != 1 || len(l.Leaf.DNSNames) != 0 {
		t.Fatalf("IPs %v, DNS %v", l.Leaf.IPAddresses, l.Leaf.DNSNames)
	}
}

func TestLeafRenewal(t *testing.T) {
	c, err := LoadOrCreate(t.TempDir())
	must(t, err)
	now := time.Now()
	c.now = func() time.Time { return now }
	a, err := c.IssueLeaf("github.com")
	must(t, err)
	now = now.Add(leafValidity - 2*leafRenew)
	b, err := c.IssueLeaf("github.com")
	must(t, err)
	if a != b {
		t.Fatal("leaf renewed too early")
	}
	now = now.Add(leafValidity - leafRenew/2 - (leafValidity - 2*leafRenew))
	d, err := c.IssueLeaf("github.com")
	must(t, err)
	if d == a {
		t.Fatal("leaf not renewed in the last hour")
	}
}

func TestLeafCappedAtCA(t *testing.T) {
	c, err := LoadOrCreate(t.TempDir())
	must(t, err)
	now := c.cert.NotAfter.Add(-time.Hour)
	c.now = func() time.Time { return now }
	l, err := c.IssueLeaf("github.com")
	must(t, err)
	if l.Leaf.NotAfter.After(c.cert.NotAfter) {
		t.Fatalf("leaf NotAfter %v is after CA NotAfter %v", l.Leaf.NotAfter, c.cert.NotAfter)
	}
}

func TestLeafCacheConcurrent(t *testing.T) {
	c, err := LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	res := make([]*tls.Certificate, 16)
	errs := make([]error, 16)
	for i := range res {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[i], errs[i] = c.IssueLeaf("api.github.com")
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range res {
		if r == nil || r != res[0] {
			t.Fatal("expected one cached cert")
		}
	}
	if _, err := c.IssueLeaf(""); err == nil {
		t.Fatal("want error for empty host")
	}
}

var big1 = big.NewInt(1)
