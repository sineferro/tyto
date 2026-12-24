// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/internal/testca"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/testing/spdmtest"
)

// The integrity capture's paths: each part's integrity resource, its certificate and its signed-measurements action.
const (
	integrityAt  = "/redfish/v1/ComponentIntegrity/G1"
	certAt       = "/redfish/v1/Chassis/RoT/Certificates/Device"
	signAt       = integrityAt + "/Actions/ComponentIntegrity.SPDMGetSignedMeasurements"
	integrity2At = "/redfish/v1/ComponentIntegrity/G2"
	cert2At      = "/redfish/v1/Chassis/RoT2/Certificates/Device"
	sign2At      = integrity2At + "/Actions/ComponentIntegrity.SPDMGetSignedMeasurements"
)

// capturedCert is a vendor's certificate resource as captured: every member the test CA must answer for is the vendor's.
const capturedCert = `{"CertificateString":"captured","CertificateType":"PEM","Issuer":{"CommonName":"Vendor CA",` +
	`"Organization":"Vendor"},"Subject":{"CommonName":"Vendor Device"},"ValidNotBefore":"2020-01-01T00:00:00Z",` +
	`"ValidNotAfter":"2030-01-01T00:00:00Z","Fingerprint":"AA:BB","FingerprintHashAlgorithm":"TPM_ALG_SHA1",` +
	`"SerialNumber":"01","SignatureAlgorithm":"sha384WithRSAEncryption","SPDM":{"SlotId":%s}}`

// digestOf is a base64 digest of n bytes, each b.
func digestOf(n int, b byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, n))
}

// measurementOf is a captured measurement of index under alg, of value, in the summary or not.
func measurementOf(index int, alg, value string, summed bool) string {
	return fmt.Sprintf(`{"MeasurementIndex":%d,"MeasurementType":"MutableFirmware","MeasurementHashAlgorithm":%q,`+
		`"Measurement":%q,"PartofSummaryHash":%t}`, index, alg, value, summed)
}

// integrityFor is the capture of one part's integrity resource at path, holding the measurements given and a summary
// under alg, none where alg is empty, and naming the certificate at cert in slot, none where slot is empty.
func integrityFor(path, cert, alg, slot string, ms ...string) neutral {
	set := `"Measurements":[` + strings.Join(ms, ",") + `]`
	if alg != "" {
		size := map[string]int{"TPM_ALG_SHA_256": 32, "TPM_ALG_SHA_384": 48}[alg]
		set += fmt.Sprintf(`,"MeasurementSummary":%q,"MeasurementSummaryHashAlgorithm":%q`, digestOf(max(size, 1), 9), alg)
	}
	auth := ""
	src := neutral{}
	if slot != "" {
		auth = `,"IdentityAuthentication":{"ResponderAuthentication":{"ComponentCertificate":{"@odata.id":"` + cert + `"}}}`
		src[cert] = fmt.Sprintf(capturedCert, slot)
	}
	src[path] = `{"SPDM":{"MeasurementSet":{` + set + `}` + auth + `},"Actions":{` +
		`"#ComponentIntegrity.SPDMGetSignedMeasurements":{"target":"` + path +
		`/Actions/ComponentIntegrity.SPDMGetSignedMeasurements"}}}`
	return src
}

// integrityOf is the capture of gpu1's integrity resource.
func integrityOf(alg, slot string, ms ...string) neutral {
	return integrityFor(integrityAt, certAt, alg, slot, ms...)
}

// sha384Pair is the usual capture: two SHA-384 measurements, both in a SHA-384 summary, and a certificate in slot 0.
func sha384Pair() neutral {
	return integrityOf("TPM_ALG_SHA_384", "0", measurementOf(1, "TPM_ALG_SHA_384", digestOf(48, 1), true),
		measurementOf(2, "TPM_ALG_SHA_384", digestOf(48, 2), true))
}

// stateOf is gpu1 holding serial with version active.
func stateOf(serial, version string) map[statekey.Key]string {
	return map[statekey.Key]string{statekey.Serial("gpu1"): serial, statekey.Slot("gpu1", "fw", statekey.Active): version,
		statekey.Serial("gpu2"): "T1", statekey.Slot("gpu2", "fw", statekey.Active): "1.0"}
}

// The part's state as captured, and as its firmware moves.
var (
	asCaptured = stateOf("S1", "1.0")
	flashed    = stateOf("S1", "2.0")
)

// attesting is a context over src whose hardware holds gpu1 and gpu2, the node started as captured, and the CA given.
func attesting(src neutral, ca *testca.CA) capability.Context {
	ctx := over(src)
	ctx.Hardware = &platform.Hardware{Components: map[string]platform.Component{
		"gpu1": {Kind: "accelerator", Firmware: []string{"fw"}}, "gpu2": {Kind: "accelerator", Firmware: []string{"fw"}}}}
	ctx.Attesting = &capability.Attesting{CA: ca, Node: 1, Armed: capability.NewArmed(), Start: asCaptured}
	return ctx
}

func attestCaps(parts ...string) platform.Capabilities {
	at := map[string]string{"gpu1": integrityAt, "gpu2": integrity2At}
	var named []platform.AttestedPart
	for _, p := range append([]string{"gpu1"}, parts...) {
		named = append(named, platform.AttestedPart{Part: p, Integrity: at[p]})
	}
	return platform.Capabilities{Attestation: &platform.Attestation{Parts: named}}
}

func caOf(t testing.TB, deployment string) *testca.CA {
	t.Helper()
	ca, err := testca.New(deployment)
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

// A capture the test CA signs is one whose measurements are base64 digests of one SHA-2 hash, each of an index of its
// own from 1 to 254 and a type SPDM 1.2 holds as a digest, its certificate in a slot from 0 to 7. With the CA on any
// other is refused, each for its own reason; with it off the part is served as captured.
func TestAttestationCapture(t *testing.T) {
	t.Parallel()
	sha := func(alg string, n int) string { return measurementOf(1, alg, digestOf(n, 1), true) }
	at := func(index string) string {
		return `{` + index + `"MeasurementHashAlgorithm":"TPM_ALG_SHA_384","Measurement":"` + digestOf(48, 1) + `"}`
	}
	for _, c := range []struct {
		name string
		src  neutral
		word string // what the refusal says, with the CA on; empty for a capture it builds on
	}{
		{"two SHA-384 measurements and a summary", sha384Pair(), ""},
		{"a SHA-256 measurement", integrityOf("", "0", sha("TPM_ALG_SHA_256", 32)), ""},
		{"a SHA-512 measurement", integrityOf("", "0", sha("TPM_ALG_SHA_512", 64)), ""},
		{"no summary and no certificate", integrityOf("", "", sha("TPM_ALG_SHA_384", 48)), ""},
		{"slot 7", integrityOf("", "7", sha("TPM_ALG_SHA_384", 48)), ""},
		{"index 254", integrityOf("", "0", measurementOf(254, "TPM_ALG_SHA_384", digestOf(48, 1), true)), ""},
		{"slot 8", integrityOf("", "8", sha("TPM_ALG_SHA_384", 48)), "slot"},
		{"slot -1", integrityOf("", "-1", sha("TPM_ALG_SHA_384", 48)), "slot"},
		{"a SHA3 measurement", integrityOf("", "0", sha("TPM_ALG_SHA3_384", 48)), "digest"},
		{"a digest one byte short", integrityOf("", "0", sha("TPM_ALG_SHA_384", 47)), "digest"},
		{"a hex digest", integrityOf("", "0", measurementOf(1, "TPM_ALG_SHA_256", strings.Repeat("ab", 32), true)),
			"digest"},
		{"two hashes", integrityOf("", "0", sha("TPM_ALG_SHA_384", 48),
			measurementOf(2, "TPM_ALG_SHA_256", digestOf(32, 2), true)), "hashes"},
		{"an index twice", integrityOf("", "0", sha("TPM_ALG_SHA_384", 48), sha("TPM_ALG_SHA_384", 48)), "index"},
		{"index 255", integrityOf("", "0", measurementOf(255, "TPM_ALG_SHA_384", digestOf(48, 1), true)), "index"},
		{"index 0", integrityOf("", "0", measurementOf(0, "TPM_ALG_SHA_384", digestOf(48, 1), true)), "index"},
		{"index -1", integrityOf("", "0", measurementOf(-1, "TPM_ALG_SHA_384", digestOf(48, 1), true)), "index"},
		{"no index", integrityOf("", "0", at("")), "index"},
		{"a null index", integrityOf("", "0", at(`"MeasurementIndex":null,`)), "index"},
		{"a type of no word", integrityOf("", "0", strings.Replace(sha("TPM_ALG_SHA_384", 48), "MutableFirmware",
			"Firmware", 1)), "type"},
		{"device mode, a raw bit stream", integrityOf("", "0", strings.Replace(sha("TPM_ALG_SHA_384", 48),
			"MutableFirmware", "DebugAndDeviceMode", 1)), "type"},
		{"no measurement", integrityOf("", "0"), "no measurement"},
		{"a summary of no hash", integrityOf("TPM_ALG_MD5", "0", sha("TPM_ALG_SHA_384", 48)), "summary"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, err := capability.New(attesting(c.src, caOf(t, "deploy-c")), attestCaps())
			if (c.word == "") != (err == nil) || err != nil && (!errors.Is(err, capability.ErrConfig) || s != nil ||
				!strings.Contains(err.Error(), c.word)) {
				t.Errorf("with the CA on, New = %v; want it refused saying %q", err, c.word)
			}
			off, err := capability.New(attesting(c.src, nil), attestCaps())
			if err != nil {
				t.Fatalf("with the CA off, New = %v; want it built", err)
			}
			if got := shownAt(off, integrityAt, snapOf(flashed)); c.word != "" && len(got) != 0 {
				t.Errorf("with the CA off a capture it cannot sign shows %v, want it as captured", got)
			}
		})
	}
	for name, ctx := range map[string]func(*capability.Context){
		"no integrity resource":             func(c *capability.Context) { c.Source = neutral{} },
		"a part the hardware does not hold": func(c *capability.Context) { c.Hardware.Components = nil },
		"no attestation context":            func(c *capability.Context) { c.Attesting = nil },
	} {
		for _, ca := range []*testca.CA{nil, caOf(t, "deploy-c")} {
			c := attesting(sha384Pair(), ca)
			ctx(&c)
			if _, err := capability.New(c, attestCaps()); !errors.Is(err, capability.ErrConfig) {
				t.Errorf("%s, CA on %v: New = %v, want ErrConfig", name, ca != nil, err)
			}
		}
	}
}

func measurementAt(i int) string {
	return fmt.Sprintf("/SPDM/MeasurementSet/Measurements/%d/Measurement", i)
}

// digestsAt are the measurements s shows at integrityAt from state, by their place in the capture.
func digestsAt(t *testing.T, s *capability.Set, state map[statekey.Key]string, n int) [][]byte {
	t.Helper()
	got := shownAt(s, integrityAt, snapOf(state))
	out := make([][]byte, n)
	for i := range out {
		var text string
		_ = json.Unmarshal([]byte(got[measurementAt(i)]), &text)
		out[i], _ = base64.StdEncoding.DecodeString(text)
	}
	return out
}

// blockOf is a DMTF measurement block as SPDM 1.2 lays it out: index, specification, size, then the value's type, size
// and digest.
func blockOf(index, kind int, digest []byte) []byte {
	b := []byte{byte(index), 0x01}
	b = binary.LittleEndian.AppendUint16(b, uint16(3+len(digest)))
	b = append(b, byte(kind))
	b = binary.LittleEndian.AppendUint16(b, uint16(len(digest)))
	return append(b, digest...)
}

// A part as captured shows its capture; one whose firmware moved shows measurements drawn from its state, each of its
// captured length and hash, and a summary hashing the blocks in it, in index order, under the summary's hash.
func TestAttestationShown(t *testing.T) {
	t.Parallel()
	src := integrityOf("TPM_ALG_SHA_256", "", measurementOf(3, "TPM_ALG_SHA_512", digestOf(64, 3), true),
		measurementOf(1, "TPM_ALG_SHA_512", digestOf(64, 1), true), measurementOf(2, "TPM_ALG_SHA_512", digestOf(64, 2), false))
	s := built(t, attesting(src, nil), attestCaps())
	if got := shownAt(s, integrityAt, snapOf(asCaptured)); len(got) != 0 {
		t.Errorf("as captured it shows %v, want the capture", got)
	}
	ms := digestsAt(t, s, flashed, 3)
	for i, m := range ms {
		if len(m) != 64 || bytes.Equal(m, bytes.Repeat([]byte{byte(i + 1)}, 64)) || i > 0 && bytes.Equal(m, ms[i-1]) {
			t.Errorf("measurement %d moved to %x, want 64 bytes of its own", i, m)
		}
	}
	if other := digestsAt(t, s, stateOf("S1", "3.0"), 3); bytes.Equal(other[0], ms[0]) {
		t.Error("two versions, neither captured, measure alike")
	}
	if moved := digestsAt(t, s, stateOf("S2", "1.0"), 3); bytes.Equal(moved[0], ms[0]) || len(moved[0]) != 64 {
		t.Error("a part replaced at the captured version shows the capture, or what the flashed part shows")
	}
	sum := sha256.Sum256(slices.Concat(blockOf(1, 1, ms[1]), blockOf(3, 1, ms[0])))
	want, _ := json.Marshal(base64.StdEncoding.EncodeToString(sum[:]))
	if got := shownAt(s, integrityAt, snapOf(flashed))["/SPDM/MeasurementSet/MeasurementSummary"]; got != string(want) {
		t.Errorf("the summary is %s, want SHA-256 of the blocks in it in index order, %s", got, want)
	}
	unsummed := built(t, attesting(integrityOf("", "", measurementOf(1, "TPM_ALG_SHA_384", digestOf(48, 1), true)), nil),
		attestCaps())
	if _, ok := shownAt(unsummed, integrityAt, snapOf(flashed))["/SPDM/MeasurementSet/MeasurementSummary"]; ok {
		t.Error("a resource captured with no summary shows one")
	}
	// A part whose firmware has no recovery image stated measures, in recovery, as one whose active version reads so.
	ctx := attesting(sha384Pair(), nil)
	plain := built(t, ctx, attestCaps())
	ctx.Attesting.Armed.Arm("gpu1", platform.SymptomRecovery, "S1")
	recovering := digestsAt(t, plain, asCaptured, 2)
	if want := digestsAt(t, built(t, attesting(sha384Pair(), nil), attestCaps()), stateOf("S1", "recovery"), 2); !slices.
		EqualFunc(recovering, want, bytes.Equal) {
		t.Error("in recovery the part does not measure as one running the image named recovery")
	}
}

// With a test CA a part's certificate resource is the chain the CA issued the part, and every member that describes
// it is the chain's; with none captured the part has no signed measurements.
func TestAttestationCertificate(t *testing.T) {
	t.Parallel()
	ca := caOf(t, "deploy-u")
	s := built(t, attesting(sha384Pair(), ca), attestCaps())
	dev := ca.Device(1, "gpu1", "S1")
	leaf := dev.Leaf()
	fingerprint := sha256.Sum256(leaf.Raw)
	colons := func(b []byte) string {
		h := strings.ToUpper(hex.EncodeToString(b))
		var parts []string
		for i := 0; i < len(h); i += 2 {
			parts = append(parts, h[i:i+2])
		}
		return strings.Join(parts, ":")
	}
	quoted := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	got := shownAt(s, certAt, snapOf(asCaptured))
	for pointer, want := range map[string]string{
		"/CertificateString":        quoted(string(dev.Chain())),
		"/CertificateType":          `"PEMchain"`,
		"/Issuer":                   quoted(map[string]string{"CommonName": leaf.Issuer.CommonName}),
		"/Subject":                  quoted(map[string]string{"CommonName": "gpu1"}),
		"/ValidNotBefore":           `"2000-01-01T00:00:00Z"`,
		"/ValidNotAfter":            `"9999-12-31T23:59:59Z"`,
		"/Fingerprint":              quoted(colons(fingerprint[:])),
		"/FingerprintHashAlgorithm": `"TPM_ALG_SHA256"`,
		"/SerialNumber":             quoted(colons(leaf.SerialNumber.Bytes())),
		"/SignatureAlgorithm":       `"1.3.101.112"`,
		"/KeyUsage":                 `["DigitalSignature"]`,
	} {
		if got[pointer] != want {
			t.Errorf("%s shows %.80s, want %.80s", pointer, got[pointer], want)
		}
	}
	var answer struct{ Certificate *struct{} }
	if a := s.Action(signAt, nil, snapOf(asCaptured)); json.Unmarshal(a.Body, &answer) != nil || answer.Certificate == nil {
		t.Errorf("the answer %s names no certificate", a.Body)
	}
	bare := built(t, attesting(integrityOf("", "", measurementOf(1, "TPM_ALG_SHA_384", digestOf(48, 1), true)), ca),
		attestCaps())
	if a := bare.Action(signAt, nil, snapOf(asCaptured)); a.Verdict != controller.Unjudged {
		t.Errorf("with no certificate captured the action is %+v, want it not supported", a)
	}
}

// evidenceOf is what a requester that trusts gpu's device as serial holds reads of s's answer to body at sign.
func evidenceOf(t *testing.T, s *capability.Set, ca *testca.CA, part, serial, sign, body string,
	state map[statekey.Key]string) (spdmtest.Evidence, map[string]any) {
	t.Helper()
	var props []controller.Property
	var members map[string]json.RawMessage
	_ = json.Unmarshal([]byte(body), &members)
	for name, v := range members {
		props = append(props, controller.Property{Pointer: "/" + name, Value: v})
	}
	a := s.Action(sign, props, snapOf(state))
	var answer map[string]any
	if a.Verdict != controller.Passed || json.Unmarshal(a.Body, &answer) != nil {
		t.Fatalf("%s answered %+v", body, a)
	}
	raw, _ := base64.StdEncoding.DecodeString(answer["SignedMeasurements"].(string))
	e, err := spdmtest.Read(raw, ca.Device(1, part, serial).Leaf().PublicKey.(ed25519.PublicKey))
	if err != nil {
		t.Fatalf("%s: the evidence reads as %v", body, err)
	}
	return e, answer
}

// The evidence names its SPDM version and algorithms as the schema does, negotiates the measurements' own hash, signs
// in the certificate's slot each block's type, and draws its nonces from the part, its serial, the request and the
// instant.
func TestAttestationEvidence(t *testing.T) {
	t.Parallel()
	ca := caOf(t, "deploy-e")
	for alg, bit := range map[string]uint32{"TPM_ALG_SHA_256": 0x02, "TPM_ALG_SHA_384": 0x04, "TPM_ALG_SHA_512": 0x08} {
		size := map[uint32]int{0x02: 32, 0x04: 48, 0x08: 64}[bit]
		m := strings.Replace(measurementOf(1, alg, digestOf(size, 1), true), "MutableFirmware", "FirmwareConfiguration", 1)
		s := built(t, attesting(integrityOf("", "3", m), ca), attestCaps())
		e, answer := evidenceOf(t, s, ca, "gpu1", "S1", signAt, `{"SlotId":3}`, asCaptured)
		if e.MeasurementHash != bit || e.Slot != 3 || len(e.Blocks) != 1 || e.Blocks[0].Type != 3 ||
			answer["Version"] != "1.2" || answer["SigningAlgorithm"] != "EdDSA ed25519" ||
			answer["HashingAlgorithm"] != "TPM_ALG_SHA_384" {
			t.Errorf("%s: read %+v, answered %v", alg, e, answer)
		}
	}
	src := sha384Pair()
	for k, v := range integrityFor(integrity2At, cert2At, "", "0", measurementOf(1, "TPM_ALG_SHA_384", digestOf(48, 5),
		true)) {
		src[k] = v
	}
	ctx := attesting(src, ca)
	ctx.Paths = append(ctx.Paths, integrity2At, cert2At)
	s := built(t, ctx, attestCaps("gpu2"))
	one, _ := evidenceOf(t, s, ca, "gpu1", "S1", signAt, `{}`, asCaptured)
	two, _ := evidenceOf(t, s, ca, "gpu2", "T1", sign2At, `{}`, asCaptured)
	if bytes.Equal(one.Nonce, two.Nonce) {
		t.Error("two parts asked at one instant sign one nonce")
	}
	nonce := strings.Repeat("ab", 32)
	given, _ := evidenceOf(t, s, ca, "gpu1", "S1", signAt, `{"Nonce":"`+nonce+`"}`, asCaptured)
	other, _ := evidenceOf(t, s, ca, "gpu1", "S1", signAt, `{"Nonce":"`+strings.Repeat("cd", 32)+`"}`, asCaptured)
	replaced, _ := evidenceOf(t, s, ca, "gpu1", "S2", signAt, `{"Nonce":"`+nonce+`"}`, stateOf("S2", "1.0"))
	if bytes.Equal(given.Responder[0], other.Responder[0]) || bytes.Equal(given.Responder[0], replaced.Responder[0]) {
		t.Error("the responder's nonce is the same for two requester nonces, or for two serials")
	}
}

// Each symptom shows from where it sits: a mismatch moves measurements away from what the part's state measures, a
// missing certificate leaves the action's answer naming none, a later symptom's form wins where two show, and with no
// test CA the action is not the capability's.
func TestAttestationSymptoms(t *testing.T) {
	t.Parallel()
	ca := caOf(t, "deploy-s")
	caps := attestCaps()
	caps.Attestation.Parts[0].Shows = []platform.SymptomForm{
		{Symptom: platform.SymptomRecovery, At: integrityAt + "#/Status/Health", Value: "Warning"},
		{Symptom: platform.SymptomMismatch, At: integrityAt + "#/Status/Health", Value: "Critical"}}
	ctx := attesting(sha384Pair(), ca)
	s := built(t, ctx, caps)
	clean := shownAt(s, integrityAt, snapOf(flashed))[measurementAt(0)]
	ctx.Attesting.Armed.Arm("gpu1", platform.SymptomMismatch, "S1")
	got := shownAt(s, integrityAt, snapOf(flashed))
	if got[measurementAt(0)] == clean || got["/Status/Health"] != `"Critical"` {
		t.Errorf("a mismatch shows %s and health %s; want other than the clean part's %s, and Critical", got[measurementAt(0)],
			got["/Status/Health"], clean)
	}
	ctx.Attesting.Armed.Arm("gpu1", platform.SymptomRecovery, "S1")
	if h := shownAt(s, integrityAt, snapOf(flashed))["/Status/Health"]; h != `"Warning"` {
		t.Errorf("mismatch and recovery show health %s, want recovery's, the later", h)
	}
	ctx.Attesting.Armed.Arm("gpu1", platform.SymptomMissingCertificate, "S1")
	var answer struct{ Certificate *struct{} }
	if a := s.Action(signAt, nil, snapOf(flashed)); json.Unmarshal(a.Body, &answer) != nil || answer.Certificate != nil {
		t.Errorf("with the certificate missing the answer is %s, want one that names none", a.Body)
	}
	want, _ := json.Marshal(string(ca.Device(1, "gpu1", "S2").Chain()))
	shownAt(s, certAt, snapOf(flashed)) // the device of S1 drawn first
	if got := shownAt(s, certAt, snapOf(stateOf("S2", "2.0")))["/CertificateString"]; got != string(want) {
		t.Errorf("a replaced part's certificate is %.60s, want the one its new serial is issued", got)
	}
	off := built(t, attesting(sha384Pair(), nil), attestCaps())
	if a := off.Action(signAt, nil, snapOf(flashed)); a.Verdict != controller.Unjudged {
		t.Errorf("with no test CA the action is %+v, want it not the capability's", a)
	}
}

// Clearing a part's symptoms ends them all, and clearing every part's ends every one.
func TestArmedClear(t *testing.T) {
	t.Parallel()
	caps := attestCaps()
	caps.Attestation.Parts[0].Shows = []platform.SymptomForm{
		{Symptom: platform.SymptomMismatch, At: integrityAt + "#/Status/Health", Value: "Critical"}}
	ctx := attesting(sha384Pair(), nil)
	s := built(t, ctx, caps)
	armed := ctx.Attesting.Armed
	for _, clear := range []func(){func() { armed.ClearPart("gpu1") }, armed.ClearAll} {
		armed.Arm("gpu1", platform.SymptomMismatch, "S1")
		clear()
		if got := shownAt(s, integrityAt, snapOf(asCaptured)); len(got) != 0 {
			t.Errorf("cleared, the part shows %v", got)
		}
	}
	armed.Arm("gpu1", platform.SymptomMismatch, "S1")
	armed.ClearPart("gpu2")
	if got := shownAt(s, integrityAt, snapOf(asCaptured)); len(got) == 0 {
		t.Error("clearing another part ended the symptom")
	}
}

// FuzzAttestationCapture builds on any captured integrity resource and certificate: the capability is built or refused
// as a configuration it cannot run, and one built shows and signs without fault.
func FuzzAttestationCapture(f *testing.F) {
	for _, src := range []neutral{sha384Pair(), integrityOf("", "", measurementOf(1, "TPM_ALG_SHA_256", digestOf(32, 1), true)),
		integrityOf("", "8", measurementOf(1, "TPM_ALG_SHA_384", digestOf(48, 1), true)),
		integrityOf("", "0", measurementOf(0, "TPM_ALG_SHA_384", digestOf(48, 1), true)),
		integrityOf("TPM_ALG_MD5", "0", measurementOf(255, "TPM_ALG_SHA3_384", digestOf(48, 1), false))} {
		f.Add(src[integrityAt], src[certAt])
	}
	ca := caOf(f, "deploy-f")
	f.Fuzz(func(t *testing.T, integrity, cert string) {
		for _, on := range []*testca.CA{nil, ca} {
			s, err := capability.New(attesting(neutral{integrityAt: integrity, certAt: cert}, on), attestCaps())
			if err != nil {
				if !errors.Is(err, capability.ErrConfig) {
					t.Fatalf("New = %v, want it built or ErrConfig", err)
				}
				continue
			}
			for _, snap := range []map[statekey.Key]string{asCaptured, flashed} {
				shownAt(s, integrityAt, snapOf(snap))
				shownAt(s, certAt, snapOf(snap))
				if a := s.Action(signAt, nil, snapOf(snap)); a.Verdict == controller.Passed && !json.Valid(a.Body) {
					t.Fatalf("the action answered %q", a.Body)
				}
			}
		}
	})
}

// counted is a view that counts the keys read of it.
type counted struct {
	machine.Instant
	reads *int
}

func (c counted) Value(k statekey.Key) (machine.Value, bool) {
	*c.reads++
	return c.Instant.Value(k)
}

// A read of a path at which no part shows anything reads no part of the machine.
func TestAttestationShownElsewhereReadsNothing(t *testing.T) {
	t.Parallel()
	s := built(t, attesting(sha384Pair(), caOf(t, "deploy-n")), attestCaps())
	for path, want := range map[string]bool{integrityAt: true, certAt: true, sysAt: false} {
		reads := 0
		s.Shown(path, nil, counted{snapOf(stateOf("S1", "1.0")), &reads})
		if (reads > 0) != want {
			t.Errorf("%s: %d keys read", path, reads)
		}
	}
}
