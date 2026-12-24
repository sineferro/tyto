// SPDX-License-Identifier: BSD-3-Clause

package testca_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/testca"
)

// certsOf is each certificate of the PEM text, in order; a block that is no certificate fails the test.
func certsOf(t *testing.T, text []byte) []*x509.Certificate {
	t.Helper()
	var out []*x509.Certificate
	for {
		var b *pem.Block
		if b, text = pem.Decode(text); b == nil {
			break
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if b.Type != "CERTIFICATE" || err != nil {
			t.Fatalf("a %s block that is no certificate: %v", b.Type, err)
		}
		out = append(out, c)
	}
	if len(bytes.TrimSpace(text)) > 0 || len(out) == 0 {
		t.Fatalf("the text holds %d certificates and %d bytes of no block", len(out), len(bytes.TrimSpace(text)))
	}
	return out
}

func caOf(t *testing.T, deployment string) *testca.CA {
	t.Helper()
	ca, err := testca.New(deployment)
	testkit.Must(t, err)
	return ca
}

func device(_ *testing.T, ca *testca.CA, node int, part, serial string) *testca.Device {
	return ca.Device(node, part, serial)
}

// verifiedUnder is the device's leaf, verified as a chain to the root alone, with the rest of its chain as intermediates.
func verifiedUnder(t *testing.T, root []byte, d *testca.Device) (*x509.Certificate, error) {
	t.Helper()
	roots := x509.NewCertPool()
	for _, c := range certsOf(t, root) {
		roots.AddCert(c)
	}
	chain := certsOf(t, d.Chain())
	mid := x509.NewCertPool()
	for _, c := range chain[1:] {
		mid.AddCert(c)
	}
	_, err := chain[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: mid})
	return chain[0], err
}

func TestRoot(t *testing.T) {
	t.Parallel()
	a := caOf(t, "deploy-a")
	roots := certsOf(t, a.Root())
	if len(roots) != 1 || !roots[0].IsCA || roots[0].CheckSignatureFrom(roots[0]) != nil {
		t.Fatalf("the root is %d certificates, want one CA that signs itself", len(roots))
	}
	if !bytes.Equal(caOf(t, "deploy-a").Root(), a.Root()) {
		t.Error("two CAs of one deployment hold different roots, want the root drawn from the deployment alone")
	}
	if bytes.Equal(caOf(t, "deploy-b").Root(), a.Root()) {
		t.Error("two deployments hold one root, want each its own")
	}
	if _, err := testca.New(""); !errors.Is(err, testca.ErrDeployment) {
		t.Errorf("New of no deployment = %v, want ErrDeployment", err)
	}
}

func TestDevice(t *testing.T) {
	t.Parallel()
	a, b := caOf(t, "deploy-a"), caOf(t, "deploy-b")
	d := device(t, a, 1, "accel1", "SYN-1")
	leaf, err := verifiedUnder(t, a.Root(), d)
	if err != nil {
		t.Fatalf("the device's chain does not verify under its root: %v", err)
	}
	if chain := certsOf(t, d.Chain()); len(chain) != 2 || !bytes.Equal(chain[1].Raw, certsOf(t, a.Root())[0].Raw) ||
		!bytes.Equal(chain[0].Raw, d.Leaf().Raw) {
		t.Errorf("the chain holds %d certificates, want the device's leaf then the root", len(chain))
	}
	// A device's certificate issues nothing, and holds the fixed validity every certificate here does.
	if leaf.IsCA || leaf.KeyUsage&x509.KeyUsageCertSign != 0 ||
		!leaf.NotBefore.Equal(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) ||
		!leaf.NotAfter.Equal(time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)) {
		t.Errorf("the leaf is a CA: %v, valid from %v to %v; want no CA, from 2000 to the end of 9999", leaf.IsCA,
			leaf.NotBefore, leaf.NotAfter)
	}
	if _, err := verifiedUnder(t, b.Root(), d); err == nil {
		t.Error("the device's chain verifies under another deployment's root")
	}
	if !bytes.Equal(device(t, caOf(t, "deploy-a"), 1, "accel1", "SYN-1").Chain(), d.Chain()) {
		t.Error("one device drawn twice holds two chains, want it drawn from its inputs alone")
	}
	for _, o := range []struct {
		what         string
		node         int
		part, serial string
	}{{"another node", 2, "accel1", "SYN-1"}, {"another part", 1, "accel2", "SYN-1"}, {"another serial", 1, "accel1", "SYN-2"}} {
		other := device(t, a, o.node, o.part, o.serial)
		ol, err := verifiedUnder(t, a.Root(), other)
		if err != nil {
			t.Errorf("%s: its chain does not verify under the root: %v", o.what, err)
			continue
		}
		if bytes.Equal(ol.RawSubjectPublicKeyInfo, leaf.RawSubjectPublicKeyInfo) || ol.SerialNumber.Cmp(leaf.SerialNumber) == 0 {
			t.Errorf("%s holds the device's key or certificate serial, want its own", o.what)
		}
	}
	msg := []byte("evidence")
	pub, ok := leaf.PublicKey.(ed25519.PublicKey)
	if !ok {
		t.Fatalf("the leaf holds a %T key, want an Ed25519 one", leaf.PublicKey)
	}
	if sig := d.Sign(msg); !ed25519.Verify(pub, msg, sig) || ed25519.Verify(pub, []byte("evidencf"), sig) {
		t.Error("the device's signature does not verify under its leaf's key alone, for its message alone")
	}
	if sig := device(t, a, 2, "accel1", "SYN-1").Sign(msg); ed25519.Verify(pub, msg, sig) {
		t.Error("another node's device signs as this one")
	}
}
