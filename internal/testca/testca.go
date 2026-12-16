// SPDX-License-Identifier: BSD-3-Clause

// Package testca is the test certificate authority a node attests its parts with: a root drawn from the deployment's
// id alone, so that every node of a deployment holds one root, and under it a device certificate for each part of each
// node, drawn from the node's number, the part and its serial. Every key is drawn from its inputs by HMAC-SHA256 and
// held in memory only; nothing here writes one anywhere. The root is a test root, never a vendor's: anyone who knows
// the deployment's id can draw its keys, so a client trusts it only to test.
package testca

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"slices"
	"strconv"
	"time"

	"github.com/sineferro/tyto/internal/identity"
)

// ErrDeployment is a CA asked for with no deployment to draw its root from.
var ErrDeployment = errors.New("testca: no deployment to draw the root from")

// errCertificate is a certificate the x509 package would not make, which no input here can cause.
var errCertificate = errors.New("testca: a certificate could not be made")

// The validity every certificate holds: fixed, so that a certificate is drawn from its inputs alone, never the clock.
var (
	notBefore = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	notAfter  = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
)

// CA is one deployment's test root.
type CA struct {
	seed []byte
	key  ed25519.PrivateKey
	cert *x509.Certificate
	pem  []byte
}

// New is the test CA of deployment, which must be named.
func New(deployment string) (*CA, error) {
	if deployment == "" {
		return nil, ErrDeployment
	}
	seed := drawn([]byte("tyto test root"), "root", deployment)
	key := ed25519.NewKeyFromSeed(seed)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "tyto test root"},
		NotBefore: notBefore, NotAfter: notAfter, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(nil, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, errCertificate
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, errCertificate
	}
	return &CA{seed: seed, key: key, cert: cert, pem: pemOf(der)}, nil
}

// Root is the root's certificate, PEM.
func (c *CA) Root() []byte { return slices.Clone(c.pem) }

// Device is one part's identity under the root: its key, its certificate and its chain.
type Device struct {
	key   ed25519.PrivateKey
	leaf  *x509.Certificate
	chain []byte
}

// Device is the identity of part, holding serial, on node: the same inputs draw the same device.
func (c *CA) Device(node int, part, serial string) *Device {
	words := []string{strconv.Itoa(node), part, serial}
	key := ed25519.NewKeyFromSeed(drawn(c.seed, append([]string{"device"}, words...)...))
	// Serial 1 is the root's; a device's is drawn above it, and positive.
	sn := new(big.Int).SetBytes(drawn(c.seed, append([]string{"serial"}, words...)...)[:16])
	tmpl := &x509.Certificate{SerialNumber: sn.Add(sn, big.NewInt(2)), Subject: pkix.Name{CommonName: part,
		SerialNumber: serial}, NotBefore: notBefore, NotAfter: notAfter, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(nil, tmpl, c.cert, key.Public(), c.key)
	if err != nil {
		panic(errCertificate)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		panic(errCertificate)
	}
	return &Device{key: key, leaf: leaf, chain: append(pemOf(der), c.pem...)}
}

// Leaf is the device's own certificate.
func (d *Device) Leaf() *x509.Certificate { return d.leaf }

// Chain is the device's certificate chain, PEM: its own certificate, then the root.
func (d *Device) Chain() []byte { return slices.Clone(d.chain) }

// Sign is the device's Ed25519 signature of msg.
func (d *Device) Sign(msg []byte) []byte { return ed25519.Sign(d.key, msg) }

// drawn is the 32 bytes drawn under key for words.
func drawn(key []byte, words ...string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(identity.Message(words...))
	return h.Sum(nil)
}

func pemOf(der []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}) }
