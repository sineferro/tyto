// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/testca"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/spdmtest"
	"github.com/sineferro/tyto/testing/testkit"
)

// attestedPart is the part the attest machine's platform measures, as the platform states it.
func attestedPart(t *testing.T, m *machines.M) platform.AttestedPart {
	t.Helper()
	a := m.PlatformAt(t, m.Bundles(t)[0]).Sets["bmc"].Capabilities.Attestation
	if a == nil || len(a.Parts) != 1 {
		t.Fatalf("the machine's platform measures %+v, want one part", a)
	}
	return a.Parts[0]
}

// integrity is what a client reads of an integrity resource: its measurements by index, decoded, its summary, the
// certificate it names, and the target of its signed-measurements action.
type integrity struct {
	measured        map[int][]byte
	summary         []byte
	cert, signedAct string
}

// integrityIn reads body, an integrity resource.
func integrityIn(t *testing.T, body []byte) integrity {
	t.Helper()
	var got struct {
		SPDM struct {
			MeasurementSet struct {
				MeasurementSummary string
				Measurements       []struct {
					MeasurementIndex int
					Measurement      string
				}
			}
			IdentityAuthentication struct {
				ResponderAuthentication struct {
					ComponentCertificate struct {
						ID string `json:"@odata.id"`
					}
				}
			}
		}
		Actions map[string]struct {
			Target string `json:"target"`
		}
	}
	testkit.Must(t, json.Unmarshal(body, &got))
	in := integrity{measured: map[int][]byte{}, cert: got.SPDM.IdentityAuthentication.ResponderAuthentication.
		ComponentCertificate.ID, signedAct: got.Actions["#ComponentIntegrity.SPDMGetSignedMeasurements"].Target}
	var err error
	in.summary, err = base64.StdEncoding.DecodeString(got.SPDM.MeasurementSet.MeasurementSummary)
	testkit.Must(t, err)
	for _, m := range got.SPDM.MeasurementSet.Measurements {
		in.measured[m.MeasurementIndex], err = base64.StdEncoding.DecodeString(m.Measurement)
		testkit.Must(t, err)
	}
	if len(in.measured) == 0 {
		t.Fatalf("the integrity resource holds no measurement: %s", body)
	}
	return in
}

// servedIntegrity is the integrity resource at path as r serves it.
func servedIntegrity(t *testing.T, r *replay, path string) integrity {
	t.Helper()
	got := r.fetch(t, "GET", path)
	if got.Status != 200 {
		t.Fatalf("GET %s = %d", path, got.Status)
	}
	return integrityIn(t, got.Body)
}

// sameMeasurements says whether a and b hold one measurement at each index, and one summary.
func sameMeasurements(a, b integrity) bool {
	return bytes.Equal(a.summary, b.summary) && maps.EqualFunc(a.measured, b.measured, bytes.Equal)
}

// movedMeasurements says whether every measurement of b and its summary differ from a's, each of a's length.
func movedMeasurements(a, b integrity) bool {
	if len(a.measured) != len(b.measured) || bytes.Equal(a.summary, b.summary) || len(a.summary) != len(b.summary) {
		return false
	}
	for i, v := range a.measured {
		if w, ok := b.measured[i]; !ok || bytes.Equal(v, w) || len(v) != len(w) {
			return false
		}
	}
	return true
}

// realised is r after an AC cycle of the host, once its BMC has booted again.
func realised(t *testing.T, r *replay) {
	t.Helper()
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"host"}`)
	r.clk.Advance(time.Minute)
}

// flashed is r with version written into the pending slot of part's firmware, not yet realised.
func flashed(t *testing.T, r *replay, part, version string) {
	t.Helper()
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
		`{"component":"`+part+`","firmware":"fw","slot":"pending","version":"`+version+`"}`)
}

func TestMeasurementsFollowTheMachine(t *testing.T) {
	t.Parallel()
	t.Run("T-ATTEST-001", func(t *testing.T) {
		m := machines.Named(t, "integrity")
		r := firstModelled(t, m)
		part := attestedPart(t, m)
		captured := integrityIn(t, resourceAt(t, r.store, part.Integrity).Body)
		if got := servedIntegrity(t, r, part.Integrity); !sameMeasurements(got, captured) {
			t.Fatal("at the node's start the part's measurements are not those captured")
		}
		flashed(t, r, part.Part, "2.1")
		if got := servedIntegrity(t, r, part.Integrity); !sameMeasurements(got, captured) {
			t.Error("with an image pending the part's measurements moved, want them those of its active image")
		}
		realised(t, r)
		other := servedIntegrity(t, r, part.Integrity)
		if !movedMeasurements(captured, other) {
			t.Fatal("the image realised, the part's measurements are not all new, each of its captured length")
		}
		flashed(t, r, part.Part, "2.0")
		realised(t, r)
		if got := servedIntegrity(t, r, part.Integrity); !sameMeasurements(got, captured) {
			t.Error("the captured image active again, the part's measurements are not those captured")
		}
		flashed(t, r, part.Part, "2.1")
		realised(t, r)
		if got := servedIntegrity(t, r, part.Integrity); !sameMeasurements(got, other) {
			t.Error("the other image active again, the part's measurements are not the ones it gave before")
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"`+part.Part+`","serial":"SYN-NEW-1"}`)
		replaced := servedIntegrity(t, r, part.Integrity)
		if !movedMeasurements(other, replaced) || !movedMeasurements(captured, replaced) {
			t.Error("the part replaced on the same image, its measurements are not all new")
		}

		unmeasured := "/redfish/v1/ComponentIntegrity/Nic1"
		want := resourceAt(t, r.store, unmeasured).Body
		flashed(t, r, "nic1", "1.1")
		realised(t, r)
		if got := r.fetch(t, "GET", unmeasured); got.Status != 200 || !bytes.Equal(got.Body, want) {
			t.Errorf("an unmeasured part's integrity resource after its image changed reads %d %.300s, want it as captured",
				got.Status, got.Body)
		}
	})
}

// Measurements follow the machine across a move to another bundle, which the parts do not see: they stay those of the
// state the node started in, whatever bundle a move puts it at.
func TestMeasurementsAcrossLevels(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "integrity")
	part := attestedPart(t, m)
	at := func(t *testing.T, r *replay, bundle string) integrity {
		t.Helper()
		if got := r.n.Bundle(); got != bundle {
			t.Fatalf("the node is at %s, want %s", got, bundle)
		}
		return servedIntegrity(t, r, part.Integrity)
	}
	// moved is the measurements of the part on 2.1, measured on a node that started on 2.0, reached as move does.
	moved := func(t *testing.T, move func(*replay)) integrity {
		t.Helper()
		r := modelServed(t, levelRig(t, "integrity"))
		captured := at(t, r, "b1")
		move(r)
		got := at(t, r, "b2")
		if !movedMeasurements(captured, got) {
			t.Error("at b2 the part shows its captured measurements, want those of its new image")
		}
		return got
	}
	self := moved(t, func(r *replay) {
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
			`{"component":"`+part.Part+`","firmware":"fw","slot":"active","version":"2.1"}`)
	})
	stated := moved(t, func(r *replay) { adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`) })
	if !sameMeasurements(self, stated) {
		t.Error("a self-levelling and an operator's move to one image measure the part apart")
	}
	cfg := levelRig(t, "integrity")
	cfg.Bundle = "b2"
	r := modelServed(t, cfg)
	captured := integrityIn(t, resourceAt(t, r.store, part.Integrity).Body)
	if got := at(t, r, "b2"); !sameMeasurements(got, captured) {
		t.Error("a node that starts at b2 does not show the captured measurements, want them those of its start")
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
	if got := at(t, r, "b1"); sameMeasurements(got, captured) || !movedMeasurements(captured, got) {
		t.Error("moved from its start at b2 to b1, the part shows the captured measurements")
	}
}

// A restore drops the symptoms armed, as it drops pins, and a replace drops those of the part, even one that keeps
// the part's serial.
func TestSymptomsDropped(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "integrity")
	part := attestedPart(t, m)
	r := attestRig(t, true)
	cert := servedIntegrity(t, r, part.Integrity).cert
	snap := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
	arming(t, r, "arm", part.Part, platform.SymptomMissingCertificate)
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
	if certificateString(t, r, cert) == "" {
		t.Error("restored, the part's certificate is still missing, want the symptom dropped")
	}
	serial, _ := r.n.Machine().View().Value(machine.Serial(part.Part))
	arming(t, r, "arm", part.Part, platform.SymptomMissingCertificate)
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace",
		`{"component":"`+part.Part+`","serial":"`+serial.Text+`"}`)
	if certificateString(t, r, cert) == "" {
		t.Error("the part replaced by one of its serial, its certificate is still missing, want the symptom dropped")
	}
}

// The verifier's own words for what fails, so that a test tells a chain or signature that fails from evidence that is
// authentic and differs from the reference.
var (
	errChain     = errors.New("the certificate chain does not verify")
	errEvidence  = errors.New("the signed measurements do not verify")
	errAppraisal = errors.New("authentic measurements that differ from the reference")
)

// integrityTypes are the DMTF value type of each measurement of the integrity machine's part, by index: mutable
// firmware and firmware configuration.
var integrityTypes = map[int]int{1: 1, 2: 3}

// evidence is what a requester that trusts pub reads of raw: the blocks by index, the index each request asked for, and
// the signed nonce. The part's measurements are SHA-384 digests, each of its captured type, signed in slot 0.
func evidence(raw []byte, pub ed25519.PublicKey) (blocks map[int][]byte, asked []int, nonce []byte, err error) {
	e, err := spdmtest.Read(raw, pub)
	if err != nil || e.Slot != 0 || e.MeasurementHash != 0x04 {
		return nil, nil, nil, errEvidence
	}
	blocks = map[int][]byte{}
	for _, b := range e.Blocks {
		if want, ok := integrityTypes[b.Index]; !ok || b.Type != want {
			return nil, nil, nil, errEvidence
		}
		blocks[b.Index] = b.Digest
	}
	return blocks, e.Asked, e.Nonce, nil
}

// verified is the leaf certificate of part's evidence on r, verified as a client that trusts root alone does: the chain
// of the certificate the integrity resource names, then the signed measurements of a fresh nonce under its leaf, which
// must hold the measurements the resource shows; then those measurements against reference, where it is given.
func verified(t *testing.T, r *replay, part platform.AttestedPart, root []byte, reference *integrity) ([]byte, error) {
	t.Helper()
	in := servedIntegrity(t, r, part.Integrity)
	var cert struct{ CertificateString, CertificateType, Fingerprint string }
	got := r.fetch(t, "GET", in.cert)
	if got.Status != 200 {
		t.Fatalf("GET %s = %d", in.cert, got.Status)
	}
	testkit.Must(t, json.Unmarshal(got.Body, &cert))
	roots, mid := x509.NewCertPool(), x509.NewCertPool()
	if block, _ := pem.Decode(root); block != nil {
		c, err := x509.ParseCertificate(block.Bytes)
		testkit.Must(t, err)
		roots.AddCert(c)
	}
	var chain []*x509.Certificate
	for rest := []byte(cert.CertificateString); ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, errChain
		}
		chain = append(chain, c)
	}
	if len(chain) == 0 {
		return nil, errChain
	}
	for _, c := range chain[1:] {
		mid.AddCert(c)
	}
	fingerprint := sha256.Sum256(chain[0].Raw)
	if _, err := chain[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: mid}); err != nil ||
		cert.CertificateType != "PEMchain" ||
		!strings.EqualFold(strings.ReplaceAll(cert.Fingerprint, ":", ""), hex.EncodeToString(fingerprint[:])) {
		return nil, errChain
	}
	nonce := bytes.Repeat([]byte{0x5a}, 32)
	got = r.fetch(t, "POST", in.signedAct, `{"Nonce":"`+hex.EncodeToString(nonce)+`","SlotId":0,"MeasurementIndices":[255]}`)
	if got.Status != 200 {
		return nil, errEvidence
	}
	var signed struct {
		SignedMeasurements, HashingAlgorithm, SigningAlgorithm string
		Certificate                                            struct {
			ID string `json:"@odata.id"`
		}
	}
	if json.Unmarshal(got.Body, &signed) != nil || signed.Certificate.ID != in.cert ||
		signed.HashingAlgorithm != "TPM_ALG_SHA_384" || signed.SigningAlgorithm != "EdDSA ed25519" {
		return nil, errEvidence
	}
	resp, err := base64.StdEncoding.DecodeString(signed.SignedMeasurements)
	pub, isEd := chain[0].PublicKey.(ed25519.PublicKey)
	if err != nil || !isEd {
		return nil, errEvidence
	}
	blocks, _, signedNonce, err := evidence(resp, pub)
	if err != nil || !bytes.Equal(signedNonce, nonce) || !maps.EqualFunc(blocks, in.measured, bytes.Equal) {
		return nil, errEvidence
	}
	if reference != nil && !maps.EqualFunc(blocks, reference.measured, bytes.Equal) {
		return chain[0].Raw, errAppraisal
	}
	return chain[0].Raw, nil
}

// rootOf is the test CA's root as n's operator gives it.
func rootOf(t *testing.T, n *node.Node) []byte {
	t.Helper()
	var got struct{ Root string }
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, n, 200, "GET", "/admin/v1/attestation/root", "")), &got))
	return []byte(got.Root)
}

// caReplicas serves the two replicas of deployment that cfg's node has, attesting with ca, until the test ends.
func caReplicas(t *testing.T, cfg rig, deployment string, ca *testca.CA) []*replay {
	t.Helper()
	res, err := cfg.resolved(t)
	testkit.Must(t, err)
	ncfg := cfg.config()
	ncfg.TestCA = ca
	clk := clock.NewDriven(epoch)
	nodes, err := node.Bind(res, ncfg, node.Replicas{Count: 2, Deployment: deployment, Deployed: true}, clk)
	testkit.Must(t, err)
	var out []*replay
	for _, n := range nodes {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- n.Serve(ctx) }()
		t.Cleanup(func() {
			cancel()
			nodetest.Within(t, done)
		})
		out = append(out, &replay{n: n, clk: clk, store: cfg.Capture, client: wireClient(t, n.RedfishAddr().String()),
			account: replayAccount})
	}
	return out
}

// arming arms or clears symptom on part through r's operator.
func arming(t *testing.T, r *replay, act, part, symptom string) {
	t.Helper()
	adminWant(t, r.n, 204, "POST", "/admin/v1/attestation/"+act, `{"part":"`+part+`","symptom":"`+symptom+`"}`)
}

func TestTestCA(t *testing.T) {
	t.Parallel()
	t.Run("T-ATTEST-002", func(t *testing.T) {
		m := machines.Named(t, "integrity")
		part := attestedPart(t, m)
		ca, err := testca.New("deploy-a")
		testkit.Must(t, err)
		nodes := caReplicas(t, modelledCfg(t, m, m.Bundles(t)[0]), "deploy-a", ca)
		a, b := nodes[0], nodes[1]
		root := rootOf(t, a.n)
		if !bytes.Equal(rootOf(t, b.n), root) {
			t.Error("two nodes of one deployment give two roots, want one")
		}
		leafA, err := verified(t, a, part, root, nil)
		if err != nil {
			t.Fatalf("with the test CA on, the part's evidence does not verify under the root: %v", err)
		}
		leafB, err := verified(t, b, part, root, nil)
		switch {
		case err != nil:
			t.Errorf("the second node's evidence does not verify under the deployment's root: %v", err)
		case bytes.Equal(leafA, leafB):
			t.Error("two nodes of one deployment present one leaf certificate, want each its own")
		}

		reference := servedIntegrity(t, a, part.Integrity)
		if _, err := verified(t, a, part, root, &reference); err != nil {
			t.Fatalf("the part's evidence does not verify against its own measurements: %v", err)
		}
		arming(t, a, "arm", part.Part, platform.SymptomMismatch)
		if _, err := verified(t, a, part, root, &reference); !errors.Is(err, errAppraisal) {
			t.Errorf("with a measurement mismatch armed the evidence verifies as %v, want it authentic and differing "+
				"from the reference", err)
		}
		arming(t, a, "clear", part.Part, platform.SymptomMismatch)
		if _, err := verified(t, a, part, root, &reference); err != nil {
			t.Errorf("the mismatch cleared, the evidence verifies as %v, want it as before", err)
		}

		off := firstModelled(t, m)
		in := integrityIn(t, resourceAt(t, off.store, part.Integrity).Body)
		got := off.fetch(t, "GET", in.cert)
		if want := resourceAt(t, off.store, in.cert).Body; got.Status != 200 || !bytes.Equal(got.Body, want) {
			t.Errorf("with the test CA off the certificate reads %d %.200s, want it as captured", got.Status, got.Body)
		}
		if _, err := verified(t, off, part, root, nil); err == nil {
			t.Error("with the test CA off the evidence verifies under the root")
		}
		if code, _ := adminSend(t, off.n, "GET", "/admin/v1/attestation/root", ""); code != 404 {
			t.Errorf("with the test CA off the operator's root answers %d, want 404", code)
		}
	})
}

// symptomPaths are the paths of the places part's forms show a symptom at, by path, and the paths of the integrity
// resource and its certificate.
func symptomPaths(part platform.AttestedPart, cert string) []string {
	paths := []string{part.Integrity, cert}
	for _, f := range part.Shows {
		path, _, _ := strings.Cut(f.At, "#")
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

// bodiesAt are the bodies r serves at each path.
func bodiesAt(t *testing.T, r *replay, paths []string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, p := range paths {
		got := r.fetch(t, "GET", p)
		if got.Status != 200 {
			t.Fatalf("GET %s = %d", p, got.Status)
		}
		out[p] = string(got.Body)
	}
	return out
}

// certificateString is the certificate text r serves at path.
func certificateString(t *testing.T, r *replay, path string) string {
	t.Helper()
	var got struct{ CertificateString *string }
	testkit.Must(t, json.Unmarshal([]byte(bodiesAt(t, r, []string{path})[path]), &got))
	if got.CertificateString == nil {
		t.Fatalf("%s holds no certificate text", path)
	}
	return *got.CertificateString
}

// attestRig is the attest machine modelled on its first bundle, its platform's symptom forms stated or not.
func attestRig(t *testing.T, stated bool) *replay {
	t.Helper()
	if stated {
		return modelServed(t, levelRig(t, "integrity"))
	}
	const file = "platforms/integrity/controllers/bmc/L1.yaml"
	return modelServed(t, levelRig(t, "integrity", machines.Cut(file, "        shows:\n", "stated:\n")))
}

func TestArmedSymptoms(t *testing.T) {
	t.Parallel()
	t.Run("T-ATTEST-003", func(t *testing.T) {
		m := machines.Named(t, "integrity")
		part := attestedPart(t, m)
		for _, stated := range []bool{true, false} {
			t.Run(fmt.Sprintf("stated=%v", stated), func(t *testing.T) {
				r := attestRig(t, stated)
				cert := servedIntegrity(t, r, part.Integrity).cert
				paths := symptomPaths(part, cert)
				before := bodiesAt(t, r, paths)
				measuredBefore := servedIntegrity(t, r, part.Integrity)
				for _, symptom := range platform.Symptoms {
					arming(t, r, "arm", part.Part, symptom)
					shown := map[string]string{} // the stated forms of the symptom, by place
					if stated {
						for _, f := range part.Shows {
							if f.Symptom == symptom {
								shown[f.At] = `"` + f.Value + `"`
							}
						}
						if len(shown) == 0 {
							t.Fatalf("the platform states no form of %s", symptom)
						}
					}
					for _, f := range part.Shows {
						path, pointer, _ := strings.Cut(f.At, "#")
						want, ok := shown[f.At]
						if !ok {
							want = servedLiteralOf(t, before[path], pointer)
						}
						if got := servedLiteral(t, r, path, pointer); got != want {
							t.Errorf("%s armed: %s reads %s, want %s", symptom, f.At, got, want)
						}
					}
					in := servedIntegrity(t, r, part.Integrity)
					moved := symptom != platform.SymptomMissingCertificate
					if moved != movedMeasurements(measuredBefore, in) || !moved && !sameMeasurements(measuredBefore, in) {
						t.Errorf("%s armed: the part's measurements moved %v, want %v", symptom, !moved, moved)
					}
					missing := symptom == platform.SymptomMissingCertificate
					if got := certificateString(t, r, cert); (got == "") != missing {
						t.Errorf("%s armed: the certificate reads %d bytes, want it missing: %v", symptom, len(got), missing)
					}
					if symptom == platform.SymptomRecovery {
						recovered := recoveredMeasurements(t, m, stated, part)
						if !sameMeasurements(in, recovered) {
							t.Error("recovery armed: the part's measurements are not those of its recovery image")
						}
					}
					arming(t, r, "clear", part.Part, symptom)
					if got := bodiesAt(t, r, paths); !maps.Equal(got, before) {
						t.Errorf("%s cleared: the part reads otherwise than before it was armed", symptom)
					}
				}
				for body, because := range map[string]string{`{"part":"nic1","symptom":"mismatch"}`: "no-attested-part",
					`{"part":"gpu9","symptom":"mismatch"}`:              "no-attested-part",
					`{"part":"` + part.Part + `","symptom":"tampered"}`: "bad-body"} {
					adminWant(t, r.n, 400, "POST", "/admin/v1/attestation/arm", body, because)
				}
			})
		}
	})
}

// servedLiteralOf is the literal body holds at pointer.
func servedLiteralOf(t *testing.T, body, pointer string) string {
	t.Helper()
	var doc map[string]any
	testkit.Must(t, json.Unmarshal([]byte(body), &doc))
	var at any = doc
	for _, seg := range strings.Split(pointer, "/")[1:] {
		obj, ok := at.(map[string]any)
		if !ok {
			t.Fatalf("the body holds nothing at %s", pointer)
		}
		at = obj[strings.ReplaceAll(strings.ReplaceAll(seg, "~1", "/"), "~0", "~")]
	}
	out, err := json.Marshal(at)
	testkit.Must(t, err)
	return string(out)
}

// recoveredMeasurements are the part's measurements on a node of its own whose machine runs the part's recovery image,
// as an interrupted flash leaves it where the firmware's rule says so.
func recoveredMeasurements(t *testing.T, m *machines.M, stated bool, part platform.AttestedPart) integrity {
	t.Helper()
	rule := m.PlatformAt(t, m.Bundles(t)[0]).Hardware.FirmwareRules["accelerator.fw"]
	if rule.Recovery == "" {
		t.Fatal("the platform states no recovery image of the part")
	}
	r := attestRig(t, stated)
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
		`{"component":"`+part.Part+`","firmware":"fw","slot":"active","version":"`+rule.Recovery+`"}`)
	return servedIntegrity(t, r, part.Integrity)
}

func TestSymptomEndsWithItsPart(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "integrity")
	part := attestedPart(t, m)
	r := attestRig(t, true)
	cert := servedIntegrity(t, r, part.Integrity).cert
	arming(t, r, "arm", part.Part, platform.SymptomMissingCertificate)
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"`+part.Part+`","serial":"SYN-NEW-2"}`)
	if certificateString(t, r, cert) == "" {
		t.Error("the part replaced, its certificate is still missing, want the symptom gone with the part")
	}
}

// The signed-measurements action takes its parameters in their forms, each optional, and refuses one out of its form in
// the family's refusal; a refusal signs nothing.
func TestSignedMeasurementsParameters(t *testing.T) {
	t.Parallel()
	m := machines.Named(t, "integrity")
	part := attestedPart(t, m)
	ca, err := testca.New("deploy-p")
	testkit.Must(t, err)
	r := caReplicas(t, modelledCfg(t, m, m.Bundles(t)[0]), "deploy-p", ca)[0]
	in := servedIntegrity(t, r, part.Integrity)
	var cert struct{ CertificateString string }
	testkit.Must(t, json.Unmarshal(r.fetch(t, "GET", in.cert).Body, &cert))
	leaf, _ := pem.Decode([]byte(cert.CertificateString))
	if leaf == nil {
		t.Fatal("the certificate holds no PEM block")
	}
	parsed, err := x509.ParseCertificate(leaf.Bytes)
	testkit.Must(t, err)
	pub, _ := parsed.PublicKey.(ed25519.PublicKey)
	nonce := strings.Repeat("ab", 32)
	for _, c := range []struct {
		body   string
		asked  []int // the index each request of the transcript asks for; nil for a refusal
		blocks []int // the measurement indices signed
		nonce  string
	}{
		{`{}`, []int{255}, []int{1, 2}, ""},
		{`{"Nonce":"` + nonce + `"}`, []int{255}, []int{1, 2}, nonce},
		{`{"Nonce":"` + strings.ToUpper(nonce) + `","SlotId":0,"MeasurementIndices":[2]}`, []int{2}, []int{2}, nonce},
		{`{"MeasurementIndices":[2,1]}`, []int{2, 1}, []int{1, 2}, ""},
		{`{"MeasurementIndices":[255]}`, []int{255}, []int{1, 2}, ""},
		{`{"Nonce":"` + nonce[2:] + `"}`, nil, nil, ""},
		{`{"Nonce":"` + nonce[2:] + `zz"}`, nil, nil, ""},
		{`{"Nonce":7}`, nil, nil, ""},
		{`{"SlotId":1}`, nil, nil, ""},
		{`{"SlotId":-1}`, nil, nil, ""},
		{`{"SlotId":"0"}`, nil, nil, ""},
		{`{"MeasurementIndices":[]}`, nil, nil, ""},
		{`{"MeasurementIndices":[3]}`, nil, nil, ""},
		{`{"MeasurementIndices":[1,1]}`, nil, nil, ""},
		{`{"MeasurementIndices":[255,1]}`, nil, nil, ""},
		{`{"MeasurementIndices":[256]}`, nil, nil, ""},
		{`{"MeasurementIndices":[0]}`, nil, nil, ""},
		{`{"SlotId":null}`, nil, nil, ""},
		{`{"MeasurementIndices":1}`, nil, nil, ""},
		{`{"Measurements":[1]}`, nil, nil, ""},
	} {
		got := r.fetch(t, "POST", in.signedAct, c.body)
		if c.asked == nil {
			_, id := errorObject(t, got.Body)
			if got.Status != 400 || strings.Contains(id, "ActionNotSupported") ||
				strings.Contains(string(got.Body), `"SignedMeasurements":`) {
				t.Errorf("%s: %d %.200s, want the family's refusal", c.body, got.Status, got.Body)
			}
			continue
		}
		var signed struct{ SignedMeasurements string }
		if got.Status != 200 || json.Unmarshal(got.Body, &signed) != nil {
			t.Errorf("%s: %d %.200s, want signed measurements", c.body, got.Status, got.Body)
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(signed.SignedMeasurements)
		testkit.Must(t, err)
		blocks, asked, signedNonce, err := evidence(raw, pub)
		if err != nil || !slices.Equal(asked, c.asked) || !slices.Equal(slices.Sorted(maps.Keys(blocks)), c.blocks) ||
			c.nonce != "" && hex.EncodeToString(signedNonce) != c.nonce {
			t.Errorf("%s: asked %v, signed blocks %v under nonce %x (%v); want %v, %v and %q", c.body, asked,
				slices.Sorted(maps.Keys(blocks)), signedNonce, err, c.asked, c.blocks, c.nonce)
		}
	}
	// With no nonce given, the evidence is drawn from the instant: the same at one, and a fresh nonce at the next.
	nonceAt := func() []byte {
		var signed struct{ SignedMeasurements string }
		testkit.Must(t, json.Unmarshal(r.fetch(t, "POST", in.signedAct, `{}`).Body, &signed))
		raw, err := base64.StdEncoding.DecodeString(signed.SignedMeasurements)
		testkit.Must(t, err)
		if again := r.fetch(t, "POST", in.signedAct, `{}`).Body; !bytes.Contains(again, []byte(signed.SignedMeasurements)) {
			t.Error("one request at one instant signs two transcripts")
		}
		_, _, n, err := evidence(raw, pub)
		testkit.Must(t, err)
		return n
	}
	first := nonceAt()
	r.clk.Advance(time.Second)
	if bytes.Equal(nonceAt(), first) {
		t.Error("two instants sign one nonce, want a fresh one at each")
	}
}
