// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"github.com/sineferro/tyto/internal/jsonwalk"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

// bundleOf is a certificate made for key, and the key, each as PEM.
func bundleOf(t testing.TB, key crypto.Signer) (cert, priv string) {
	t.Helper()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tmpl := x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "c"}, NotBefore: at,
		NotAfter: at.Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	k, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: k}))
}

func ecKey(t testing.TB, c elliptic.Curve) crypto.Signer {
	t.Helper()
	k, err := ecdsa.GenerateKey(c, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func rsaKey(t testing.TB, bits int) crypto.Signer {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits) //nolint:gosec // the weak sizes are the refusals under test
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// Only a pair the service can present at TLS 1.2 and 1.3 alike is taken.
func TestServedKeys(t *testing.T) {
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		key  crypto.Signer
		ok   bool
	}{
		{"ECDSA P-256", ecKey(t, elliptic.P256()), true},
		{"ECDSA P-384", ecKey(t, elliptic.P384()), true},
		{"ECDSA P-521", ecKey(t, elliptic.P521()), true},
		{"Ed25519", ed, true},
		{"RSA 2048", rsaKey(t, 2048), true},
		{"RSA 1024", rsaKey(t, 1024), false},
		{"ECDSA P-224", ecKey(t, elliptic.P224()), false},
	} {
		cert, key := bundleOf(t, c.key)
		sv, err := ParseServiceCertificate([]byte(cert + key))
		if (err == nil) != c.ok {
			t.Errorf("%s: %v, want taken %v", c.name, err, c.ok)
		}
		for _, v := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
			if err == nil && handshake(sv.pair, v) != nil {
				t.Errorf("%s: taken, but a handshake at %s fails", c.name, tls.VersionName(v))
			}
		}
	}
}

// rsaOf is an RSA public key of a modulus of bits bits; no private key matches it.
func rsaOf(bits int) *rsa.PublicKey {
	return &rsa.PublicKey{N: new(big.Int).SetBit(big.NewInt(1), bits-1, 1), E: 65537}
}

// chainOf is a CA certificate for pub, signed by a key of its own, as PEM.
func chainOf(t testing.TB, pub crypto.PublicKey) string {
	t.Helper()
	signer := ecKey(t, elliptic.P256())
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tmpl := x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "ca"}, NotBefore: at,
		NotAfter: at.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, pub, signer)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// A Go client refuses an RSA key past 8192 bits in any certificate presented, and a leaf whose stated key usage does
// not sign; a chain certificate's key is otherwise its issuer's matter.
func TestPresentable(t *testing.T) {
	ec := ecKey(t, elliptic.P256()).Public()
	for _, c := range []struct {
		name string
		cert x509.Certificate
		leaf bool
		ok   bool
	}{
		{"an RSA leaf of 8192 bits", x509.Certificate{PublicKey: rsaOf(8192)}, true, true},
		{"an RSA leaf of 8193 bits", x509.Certificate{PublicKey: rsaOf(8193)}, true, false},
		{"an RSA leaf of 2047 bits", x509.Certificate{PublicKey: rsaOf(2047)}, true, false},
		{"an RSA chain certificate of 1024 bits", x509.Certificate{PublicKey: rsaOf(1024)}, false, true},
		{"an RSA chain certificate of 8193 bits", x509.Certificate{PublicKey: rsaOf(8193)}, false, false},
		{"a leaf that states no key usage", x509.Certificate{PublicKey: ec}, true, true},
		{"a leaf whose key usage signs", x509.Certificate{PublicKey: ec,
			KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign}, true, true},
		{"an ECDSA leaf whose key usage does not sign", x509.Certificate{PublicKey: ec,
			KeyUsage: x509.KeyUsageKeyEncipherment}, true, false},
		{"an RSA leaf whose key usage does not sign", x509.Certificate{PublicKey: rsaOf(2048),
			KeyUsage: x509.KeyUsageKeyEncipherment}, true, false},
		{"a CA leaf", x509.Certificate{PublicKey: ec, KeyUsage: x509.KeyUsageCertSign}, true, false},
		{"a chain certificate that does not sign", x509.Certificate{PublicKey: ec,
			KeyUsage: x509.KeyUsageCertSign}, false, true},
		{"an ECDSA chain certificate on P-224", x509.Certificate{PublicKey: ecKey(t, elliptic.P224()).Public()}, false,
			true},
		{"a chain certificate of a key no server signs with", x509.Certificate{}, false, true},
		{"a leaf of a key no server signs with", x509.Certificate{}, true, false},
	} {
		if got := presentable(&c.cert, c.leaf); got != c.ok {
			t.Errorf("%s: %v, want %v", c.name, got, c.ok)
		}
	}
}

// handshake is the error of a handshake at version v of a server presenting pair and a client that takes it.
func handshake(pair tls.Certificate, v uint16) error {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	server := tls.Server(a, &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: v, MaxVersion: v})
	go func() { _ = server.Handshake() }()
	client := &tls.Config{InsecureSkipVerify: true, MinVersion: v, MaxVersion: v} //nolint:gosec // reads what is presented
	return tls.Client(b, client).Handshake()
}

// other is a key of another certificate, as PEM.
func other(t testing.TB) string {
	_, k := bundleOf(t, ecKey(t, elliptic.P256()))
	return k
}

// A pair is kept as its certificates and then its key, each PEM alone, whatever came between or before them; a pair
// kept parses to itself.
func TestServedNormalised(t *testing.T) {
	cert, key := bundleOf(t, ecKey(t, elliptic.P256()))
	padded := "junk\n" + key + strings.Repeat("\x01", 5400) + "\n" + cert + "\x00\x00"
	s, err := ParseServiceCertificate([]byte(padded))
	if err != nil {
		t.Fatal(err)
	}
	if string(s.PEM) != cert+key || s.Certs != cert {
		t.Errorf("kept %q reading back %q, want the certificate then the key, and the certificate", s.PEM, s.Certs)
	}
	if two, err := ParseServiceCertificate([]byte(cert + key + other(t))); err != nil || string(two.PEM) != cert+key {
		t.Errorf("a pair with a second key kept as %q, %v; want the first key", two.PEM, err)
	}
	again, err := ParseServiceCertificate(s.PEM)
	if err != nil || !bytes.Equal(again.PEM, s.PEM) {
		t.Errorf("the kept pair parses to %q, %v; want itself", again.PEM, err)
	}
	for _, legacy := range []crypto.Signer{rsaKey(t, 2048), ecKey(t, elliptic.P384())} {
		cert, pkcs8 := bundleOf(t, legacy)
		var der []byte
		var kind string
		switch k := legacy.(type) {
		case *rsa.PrivateKey:
			der, kind = x509.MarshalPKCS1PrivateKey(k), "RSA PRIVATE KEY"
		case *ecdsa.PrivateKey:
			der, _ = x509.MarshalECPrivateKey(k)
			kind = "EC PRIVATE KEY"
		}
		s, err := ParseServiceCertificate(append(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), cert...))
		if err != nil || string(s.PEM) != cert+pkcs8 {
			t.Errorf("an %s kept as %q, %v; want the certificate then the key as PKCS #8", kind, s.PEM, err)
		}
	}
}

// A snapshot reads a pair kept as PEM up to the most its quoting can take, and no more.
func TestServedRead(t *testing.T) {
	most := maxServed + maxServed/16 - 2
	for n, ok := range map[int]bool{most: true, most + 1: false} {
		form := `{"store":[],"reports":[],"lockdown":false,"accounts":[],"nextAccount":1,"served":"` +
			strings.Repeat("A", n) + `"}`
		if _, err := ReadDurable(jsonwalk.New([]byte(form)), 0, 0, 0); (err == nil) != ok {
			t.Errorf("a pair of %d bytes read %v, want read %v", n, err, ok)
		}
	}
}

// A bundle with no certificate, no key, a key of another certificate, past the bound, whose certificates read back
// past a stored value's bound, or with a chain block no client can read, is refused; a chain a client reads is taken.
func TestServedRefused(t *testing.T) {
	cert, key := bundleOf(t, ecKey(t, elliptic.P256()))
	_, other := bundleOf(t, ecKey(t, elliptic.P256()))
	long, _ := bundleOf(t, rsaKey(t, 4096))
	junk := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a certificate")}))
	empty := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE"}))
	for name, b := range map[string]string{
		"no certificate":         key,
		"no key":                 cert,
		"a key of another":       cert + other,
		"past the bound":         cert + key + strings.Repeat(" ", maxServed),
		"a chain past the read":  cert + strings.Repeat(long, 3) + key,
		"no PEM":                 "certificate",
		"a junk chain block":     cert + junk + key,
		"an empty chain block":   cert + empty + key,
		"a chain RSA past 8192":  cert + chainOf(t, rsaOf(10240)) + key,
		"a junk block before it": junk + cert + key,
	} {
		if _, err := ParseServiceCertificate([]byte(b)); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	for name, chain := range map[string]string{"an RSA CA of 8192 bits": chainOf(t, rsaOf(8192)),
		"an RSA CA of 1024 bits": chainOf(t, rsaOf(1024))} {
		if s, err := ParseServiceCertificate([]byte(cert + chain + key)); err != nil || s.Certs != cert+chain {
			t.Errorf("a chain with %s: %v, want it taken whole", name, err)
		}
	}
}

// FuzzCertificatePair reads any bundle: one taken holds a pair kept as plain PEM that parses to itself, and reads back
// its certificates alone, within a stored value's bound.
func FuzzCertificatePair(f *testing.F) {
	cert, key := bundleOf(f, ecKey(f, elliptic.P256()))
	_, other := bundleOf(f, ecKey(f, elliptic.P256()))
	rsa2048 := rsaKey(f, 2048)
	rsaCert, _ := bundleOf(f, rsa2048)
	pkcs1 := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(rsa2048.(*rsa.PrivateKey))}))
	for _, b := range []string{cert + key, key + cert, cert, key, cert + other, "", "-----BEGIN CERTIFICATE-----\n",
		key + "\x01\n" + cert, pkcs1 + rsaCert} {
		f.Add([]byte(b))
	}
	f.Fuzz(func(t *testing.T, bundle []byte) {
		s, err := ParseServiceCertificate(bundle)
		if err != nil {
			return
		}
		quoted, _ := json.Marshal(s.Certs)
		if len(quoted) > maxValue || strings.Contains(s.Certs, "PRIVATE KEY") || len(s.PEM) > maxServed {
			t.Fatalf("kept %q reading back %q", s.PEM, s.Certs)
		}
		for _, c := range s.PEM {
			if c != '\n' && (c < ' ' || c > '~') {
				t.Fatalf("kept a byte %q", c)
			}
		}
		if again, err := ParseServiceCertificate(s.PEM); err != nil || !bytes.Equal(again.PEM, s.PEM) {
			t.Fatalf("the kept pair parses to %q, %v", again.PEM, err)
		}
	})
}
