// SPDX-License-Identifier: BSD-3-Clause

package testkit

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Unstarted is httptest.NewUnstartedServer for h, listening on Loopback: its caller edits it and starts it. StartTLS
// presents a certificate naming the address, which httptest's own names only as 127.0.0.1, so that Client verifies it.
func Unstarted(t testing.TB, h http.Handler) *httptest.Server {
	t.Helper()
	ln, err := net.Listen("tcp", Loopback())
	Must(t, err)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	Must(t, err)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), IPAddresses: []net.IP{ln.Addr().(*net.TCPAddr).IP},
		NotBefore: time.Unix(0, 0), NotAfter: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	Must(t, err)
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	srv := &http.Server{Handler: h} //nolint:gosec // a test's server, which only the test's own clients reach
	return &httptest.Server{Listener: ln, Config: srv, TLS: &tls.Config{Certificates: []tls.Certificate{cert}}}
}
