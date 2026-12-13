// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"

	"github.com/sineferro/tyto/internal/tlscert"
	"time"
)

// certificates returns the certificate to present, and the one a swap switches to, nil without a
// swap. Each generated one is made here, once.
func certificates(tc *TLS, now time.Time) (first, second *tls.Certificate, err error) {
	if tc == nil {
		tc = &TLS{}
	}
	if first, err = orGenerated(tc.Cert, now); err != nil || tc.Swap == nil {
		return first, nil, err
	}
	second, err = orGenerated(tc.Swap.Cert, now)
	return first, second, err
}

func orGenerated(c *tls.Certificate, now time.Time) (*tls.Certificate, error) {
	if c != nil {
		return c, nil
	}
	gen, err := selfSigned(now)
	return &gen, err
}

// selfSigned makes the per-run certificate. Clients do not verify it, so it carries only what a
// TLS server needs, dated from the injected clock like everything else.
func selfSigned(now time.Time) (tls.Certificate, error) {
	return tlscert.SelfSigned(x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "stubbmc"},
		NotBefore:    now,
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	})
}
