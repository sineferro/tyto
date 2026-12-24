// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"slices"
	"strings"
)

// maxServed is the most bytes of a certificate and key the controller's service presents, as given and as kept.
const maxServed = 16 << 10

// The RSA keys the service presents: current client policies refuse a smaller leaf key, and a Go client any certificate
// whose key is larger.
const (
	minRSA = 2048
	maxRSA = 8192
)

// ServiceCertificate is a certificate chain and its private key the controller's service presents.
type ServiceCertificate struct {
	// PEM is the chain and then the key, each block re-encoded alone, as a snapshot keeps them.
	PEM []byte
	// Certs is the chain alone, as PEM, as the certificate resource reads it back.
	Certs string
	pair  tls.Certificate
}

// errServed is the error ParseServiceCertificate returns for a bundle the service could not present.
var errServed = errors.New("controller: not a certificate and key the service can present")

// ParseServiceCertificate reads bundle, PEM certificates and the private key of the first, in any order and among any other text,
// into the pair the service presents. It refuses a bundle past maxServed, one whose chain reads back past a stored
// value's bound, a certificate a client cannot read, and a key the service could not present at TLS 1.2 and 1.3 alike.
func ParseServiceCertificate(bundle []byte) (*ServiceCertificate, error) {
	if len(bundle) > maxServed {
		return nil, errServed
	}
	var certs, key []byte
	var chain []*x509.Certificate
	for rest := bundle; ; {
		var b *pem.Block
		if b, rest = pem.Decode(rest); b == nil {
			break
		}
		switch {
		case b.Type == "CERTIFICATE":
			c, err := x509.ParseCertificate(b.Bytes)
			if err != nil || !presentable(c, len(chain) == 0) {
				return nil, errServed
			}
			chain = append(chain, c)
			certs = append(certs, pem.EncodeToMemory(&pem.Block{Type: b.Type, Bytes: b.Bytes})...)
		case key == nil && (b.Type == "PRIVATE KEY" || strings.HasSuffix(b.Type, " PRIVATE KEY")):
			key = pem.EncodeToMemory(&pem.Block{Type: b.Type, Bytes: b.Bytes})
		}
	}
	pair, err := tls.X509KeyPair(certs, key)
	if err != nil {
		return nil, errServed
	}
	der, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		return nil, errServed
	}
	s := &ServiceCertificate{PEM: slices.Concat(certs, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		Certs: string(certs), pair: pair}
	if quoted, _ := json.Marshal(s.Certs); len(s.PEM) > maxServed || len(quoted) > maxValue {
		return nil, errServed
	}
	return s, nil
}

// presentable says whether clients take c in a handshake: a leaf whose key a Go TLS server signs with at TLS 1.2
// and 1.3 alike, and whose key usage, where stated, signs, as an OpenSSL client requires; and no certificate, leaf or
// chain, with an RSA key past what a Go client takes.
func presentable(c *x509.Certificate, leaf bool) bool {
	if leaf && c.KeyUsage != 0 && c.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		return false
	}
	switch k := c.PublicKey.(type) {
	case *rsa.PublicKey:
		n := k.N.BitLen()
		return n <= maxRSA && (!leaf || n >= minRSA)
	case *ecdsa.PublicKey:
		return !leaf || k.Curve == elliptic.P256() || k.Curve == elliptic.P384() || k.Curve == elliptic.P521()
	case ed25519.PublicKey:
		return true
	}
	return !leaf
}
