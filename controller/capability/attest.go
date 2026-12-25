// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"cmp"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/framing"
	"github.com/sineferro/tyto/internal/testca"
	"github.com/sineferro/tyto/machine"
)

// Attesting is what the attestation capability of a node's controllers runs over: the node's test CA, nil to serve
// every certificate as captured and sign nothing; the node's number, which its devices' keys are drawn for; the
// symptoms the operator armed; and the machine's state as the node started, which the captured measurements are of.
type Attesting struct {
	CA    *testca.CA
	Node  int
	Armed *Armed
	Start map[statekey.Key]string
}

// Armed is the attestation symptoms an operator armed on a node's parts. A symptom stands on the part it was armed on
// until it is cleared or the part is replaced. It is safe for concurrent use.
type Armed struct {
	mu sync.Mutex
	on map[[2]string]string // the serial the part held when the symptom was armed, by part and symptom
}

// NewArmed is a table with no symptom armed.
func NewArmed() *Armed { return &Armed{on: map[[2]string]string{}} }

// Arm arms symptom on part, which holds serial.
func (a *Armed) Arm(part, symptom, serial string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.on[[2]string{part, symptom}] = serial
}

// Clear clears symptom on part.
func (a *Armed) Clear(part, symptom string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.on, [2]string{part, symptom})
}

// ClearPart clears every symptom on part.
func (a *Armed) ClearPart(part string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	maps.DeleteFunc(a.on, func(k [2]string, _ string) bool { return k[0] == part })
}

// ClearAll clears every symptom.
func (a *Armed) ClearAll() {
	a.mu.Lock()
	defer a.mu.Unlock()
	clear(a.on)
}

// stands says whether symptom stands on part, which holds serial: it was armed on the part as it holds serial now.
func (a *Armed) stands(part, symptom, serial string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	was, ok := a.on[[2]string{part, symptom}]
	return ok && was == serial
}

// attest is the attestation capability: the parts it measures.
type attest struct {
	at    *Attesting
	parts []*measured
}

// measured is one part measured: its integrity resource as captured, and the device it signs as.
type measured struct {
	id, integrity string
	firmware      []string // its firmware kinds, in the hardware's order
	recovery      []string // the version each kind reads in recovery
	cert          string   // the certificate its integrity resource names; "" for none
	slot          int      // the certificate's SPDM slot
	action        string   // the target of its signed-measurements action; "" for none
	meas          uint32   // the MeasurementHashAlgo bit of the hash its measurements are under
	ms            []measurement
	summary       *measurement // nil where the resource captured none
	shows         []form

	mu     sync.Mutex
	serial string // the serial dev was drawn for
	dev    *testca.Device
}

// measurement is one captured measurement: where it sits, what it held, and its form.
type measurement struct {
	index    int
	pointer  string
	captured string
	size     int
	kind     int  // the DMTF measurement value type
	summed   bool // part of the summary hash
	alg      string
}

// form is a value a symptom shows at a place.
type form struct{ symptom, path, pointer, value string }

// The evidence the test CA signs, as the action's answer names it.
const (
	hashAlgorithm = "TPM_ALG_SHA_384"
	signAlgorithm = "EdDSA ed25519"
	maxIndex      = 254 // the last measurement index; 0 asks for the count, 255 for all
	maxSlot       = 7
)

// hashes are the hash algorithms a measurement may be captured under: each one's digest length, its MeasurementHashAlgo
// bit, and its hash.
var hashes = map[string]struct {
	size int
	meas uint32
	new  func() hash.Hash
}{"TPM_ALG_SHA_256": {32, 0x02, sha256.New}, "TPM_ALG_SHA_384": {48, 0x04, sha512.New384},
	"TPM_ALG_SHA_512": {64, 0x08, sha512.New}}

// measurementKinds are the DMTF measurement value type of each Redfish MeasurementType SPDM 1.2 holds as a digest.
// Device mode is a raw bit stream there, and the schema's later types are not SPDM 1.2's.
var measurementKinds = map[string]int{"ImmutableROM": 0, "MutableFirmware": 1, "HardwareConfiguration": 2,
	"FirmwareConfiguration": 3, "MeasurementManifest": 4, "MutableFirmwareVersion": 6,
	"MutableFirmwareSecurityVersionNumber": 7}

// What a capture the test CA cannot sign is refused for, each its own word.
var (
	errNoMeasurement = fmt.Errorf("%w: an integrity resource with no measurement", ErrConfig)
	errDigest        = fmt.Errorf("%w: a measurement that is no base64 digest of a SHA-2 hash", ErrConfig)
	errHashes        = fmt.Errorf("%w: measurements under two hashes", ErrConfig)
	errIndex         = fmt.Errorf("%w: a measurement of no index of its own from 1 to 254", ErrConfig)
	errType          = fmt.Errorf("%w: a measurement type SPDM 1.2 holds as no digest", ErrConfig)
	errSummary       = fmt.Errorf("%w: a summary hash of no SHA-2 hash's length", ErrConfig)
	errCertificate   = fmt.Errorf("%w: a component certificate not captured whole", ErrConfig)
	errSlot          = fmt.Errorf("%w: an SPDM slot outside 0 to 7", ErrConfig)
)

// kindOf is the DMTF value type of a measurement of Redfish type t; one captured with no type is taken for mutable
// firmware, which is what a part's measurements are most often of.
func kindOf(t string) (int, bool) {
	if t == "" {
		return measurementKinds["MutableFirmware"], true
	}
	k, ok := measurementKinds[t]
	return k, ok
}

// integrityBody is what the capability reads of a captured integrity resource.
type integrityBody struct {
	SPDM struct {
		MeasurementSet         measurementSet
		IdentityAuthentication struct {
			ResponderAuthentication struct {
				ComponentCertificate ref
			}
		}
	}
	Actions map[string]struct {
		Target string `json:"target"`
	}
}

// measurementSet is what the capability reads of a captured measurement set.
type measurementSet struct {
	MeasurementSummary              *string
	MeasurementSummaryHashAlgorithm string
	Measurements                    []struct {
		MeasurementIndex         *int
		Measurement              string
		MeasurementHashAlgorithm string
		MeasurementType          string
		PartofSummaryHash        bool
	}
}

func buildAttest(s *Set, b *building, caps platform.Capabilities) error {
	at, hw := b.ctx.Attesting, b.ctx.Hardware
	if at == nil || at.Armed == nil || hw == nil {
		return ErrConfig
	}
	a := &attest{at: at}
	for _, p := range caps.Attestation.Parts {
		m, err := b.measured(hw, p)
		var shape *shapeError
		switch {
		case errors.As(err, &shape) && at.CA == nil:
			// With no test CA nothing is signed, so a part the CA could not sign is served as captured.
			continue
		case shape != nil:
			return shape.err
		case err != nil:
			return err
		}
		a.parts = append(a.parts, m)
	}
	s.attest = a
	s.parts = append(s.parts, a)
	return nil
}

// shapeError is a capture the test CA cannot sign.
type shapeError struct{ err error }

func (e *shapeError) Error() string { return e.err.Error() }

// measured is the part p as its integrity resource was captured: an error where the hardware or the capture does not
// hold it, a shapeError where its capture is not one the test CA can sign.
func (b *building) measured(hw *platform.Hardware, p platform.AttestedPart) (*measured, error) {
	c, ok := hw.Components[p.Part]
	path, err := b.resolved(p.Integrity)
	var in integrityBody
	if !ok || err != nil || !body(b.ctx.Source, path, &in) {
		return nil, ErrConfig
	}
	m := &measured{id: p.Part, integrity: path, firmware: c.Firmware,
		cert:   in.SPDM.IdentityAuthentication.ResponderAuthentication.ComponentCertificate.ID,
		action: in.Actions["#ComponentIntegrity.SPDMGetSignedMeasurements"].Target}
	for _, f := range c.Firmware {
		r, _ := hw.FirmwareRule(p.Part, f)
		m.recovery = append(m.recovery, cmp.Or(r.Recovery, "recovery"))
	}
	if err := m.measurements(in.SPDM.MeasurementSet); err != nil {
		return nil, &shapeError{err}
	}
	if m.cert != "" {
		var cert struct {
			SPDM struct {
				SlotID *int `json:"SlotId"`
			}
		}
		if !body(b.ctx.Source, m.cert, &cert) {
			return nil, &shapeError{errCertificate}
		}
		if id := cert.SPDM.SlotID; id != nil {
			if *id < 0 || *id > maxSlot {
				return nil, &shapeError{errSlot}
			}
			m.slot = *id
		}
	}
	for _, f := range p.Shows {
		at, pointer, _ := strings.Cut(f.At, "#")
		path, err := b.resolved(at)
		if err != nil {
			return nil, err
		}
		m.shows = append(m.shows, form{symptom: f.Symptom, path: path, pointer: pointer, value: f.Value})
	}
	return m, nil
}

// measurements reads the captured set: each measurement a digest under the hash of the first, of an index of its own
// that names one block, and of a type SPDM 1.2 holds as a digest; and its summary.
func (m *measured) measurements(set measurementSet) error {
	if len(set.Measurements) == 0 {
		return errNoMeasurement
	}
	seen := map[int]bool{}
	for i, x := range set.Measurements {
		ms, ok := captured(x.Measurement, x.MeasurementHashAlgorithm)
		kind, typed := kindOf(x.MeasurementType)
		switch {
		case !ok:
			return errDigest
		case i > 0 && ms.alg != m.ms[0].alg:
			return errHashes
		case x.MeasurementIndex == nil || *x.MeasurementIndex < 1 || *x.MeasurementIndex > maxIndex ||
			seen[*x.MeasurementIndex]:
			return errIndex
		case !typed:
			return errType
		}
		seen[*x.MeasurementIndex] = true
		ms.index, ms.kind, ms.summed = *x.MeasurementIndex, kind, x.PartofSummaryHash
		ms.pointer = "/SPDM/MeasurementSet/Measurements/" + strconv.Itoa(i) + "/Measurement"
		m.ms = append(m.ms, ms)
	}
	if s := set.MeasurementSummary; s != nil {
		sum, ok := captured(*s, set.MeasurementSummaryHashAlgorithm)
		if !ok {
			return errSummary
		}
		sum.pointer = "/SPDM/MeasurementSet/MeasurementSummary"
		m.summary = &sum
	}
	m.meas = hashes[m.ms[0].alg].meas
	return nil
}

// captured is a measurement captured as base64 text under alg, which must be a digest of alg's length.
func captured(text, alg string) (measurement, bool) {
	h, ok := hashes[alg]
	if b, err := base64.StdEncoding.DecodeString(text); !ok || err != nil || len(b) != h.size {
		return measurement{}, false
	}
	return measurement{captured: text, size: h.size, alg: alg}, true
}

// heldText is the text snap holds at key, valid or not.
func heldText(snap machine.Instant, key statekey.Key) string {
	v, _ := snap.Value(key)
	return v.Text
}

// reading is what a part measures as snap holds it: its serial and active images, and the symptoms standing on it.
type reading struct {
	serial              string
	versions            []string
	mismatch, recovery  bool
	missing, asCaptured bool
}

func (a *attest) read(m *measured, snap machine.Instant) reading {
	r := reading{serial: heldText(snap, statekey.Serial(m.id))}
	r.asCaptured = r.serial == a.at.Start[statekey.Serial(m.id)]
	for _, f := range m.firmware {
		k := statekey.Slot(m.id, f, statekey.Active)
		v := heldText(snap, k)
		r.versions = append(r.versions, v)
		r.asCaptured = r.asCaptured && v == a.at.Start[k]
	}
	r.mismatch = a.at.Armed.stands(m.id, platform.SymptomMismatch, r.serial)
	r.missing = a.at.Armed.stands(m.id, platform.SymptomMissingCertificate, r.serial)
	if r.recovery = a.at.Armed.stands(m.id, platform.SymptomRecovery, r.serial); r.recovery {
		r.versions = m.recovery
	}
	r.asCaptured = r.asCaptured && !r.mismatch && !r.recovery
	return r
}

// digests are the part's measurements as it reads, each of its captured length, and its summary, nil where none.
func (m *measured) digests(r reading) (ms [][]byte, sum []byte) {
	for _, x := range m.ms {
		if r.asCaptured {
			ms = append(ms, decoded(x))
			continue
		}
		words := append([]string{"measurement", m.id, r.serial, strconv.Itoa(x.index)}, r.versions...)
		if r.mismatch {
			words = append(words, platform.SymptomMismatch)
		}
		ms = append(ms, expand(framing.Message(words...), x.size))
	}
	if m.summary == nil {
		return ms, nil
	}
	if r.asCaptured {
		return ms, decoded(*m.summary)
	}
	h := hashes[m.summary.alg].new()
	for _, i := range m.byIndex() {
		if x := m.ms[i]; x.summed {
			h.Write(blockOf(block{index: x.index, kind: x.kind, digest: ms[i]}))
		}
	}
	return ms, h.Sum(nil)
}

// byIndex is the positions in m.ms of its measurements, in index order.
func (m *measured) byIndex() []int {
	out := make([]int, len(m.ms))
	for i := range out {
		out[i] = i
	}
	slices.SortFunc(out, func(x, y int) int { return m.ms[x].index - m.ms[y].index })
	return out
}

// decoded is the digest x was captured holding.
func decoded(x measurement) []byte {
	b, _ := base64.StdEncoding.DecodeString(x.captured)
	return b
}

// expand is n bytes drawn from msg: SHA-512 of a counter and msg, as many blocks as it takes.
func expand(msg []byte, n int) []byte {
	var out []byte
	for i := byte(0); len(out) < n; i++ {
		h := sha512.New()
		h.Write([]byte{i})
		h.Write(msg)
		out = h.Sum(out)
	}
	return out[:n]
}

func (a *attest) claims() []controller.Place {
	var out []controller.Place
	for _, m := range a.parts {
		for _, x := range m.ms {
			out = append(out, controller.Place{Path: m.integrity, Pointer: x.pointer})
		}
		if m.summary != nil {
			out = append(out, controller.Place{Path: m.integrity, Pointer: m.summary.pointer})
		}
		if m.cert != "" {
			out = append(out, controller.Place{Path: m.cert, Pointer: certificateString})
		}
		for _, p := range certMembers {
			if m.cert != "" && a.at.CA != nil {
				out = append(out, controller.Place{Path: m.cert, Pointer: p})
			}
		}
		for _, f := range m.shows {
			out = append(out, controller.Place{Path: f.path, Pointer: f.pointer})
		}
	}
	slices.SortFunc(out, func(x, y controller.Place) int {
		return strings.Compare(x.Path+"#"+x.Pointer, y.Path+"#"+y.Pointer)
	})
	return slices.Compact(out)
}

func (*attest) properties(map[controller.Place]controller.WriteRule) {}

// certMembers are the members of a certificate resource that describe the certificate, which the test CA's answer for.
var certMembers = []string{"/CertificateType", "/Issuer", "/Subject", "/ValidNotBefore", "/ValidNotAfter",
	"/Fingerprint", "/FingerprintHashAlgorithm", "/SerialNumber", "/SignatureAlgorithm", "/KeyUsage"}

// described is what a certificate resource holding d's chain says of it, by member.
func described(d *testca.Device) map[string]any {
	leaf := d.Leaf()
	fingerprint := sha256.Sum256(leaf.Raw)
	return map[string]any{
		"/CertificateType":          "PEMchain",
		"/Issuer":                   map[string]string{"CommonName": leaf.Issuer.CommonName},
		"/Subject":                  map[string]string{"CommonName": leaf.Subject.CommonName},
		"/ValidNotBefore":           leaf.NotBefore.UTC().Format(time.RFC3339),
		"/ValidNotAfter":            leaf.NotAfter.UTC().Format(time.RFC3339),
		"/Fingerprint":              colonHex(fingerprint[:]),
		"/FingerprintHashAlgorithm": "TPM_ALG_SHA256",
		"/SerialNumber":             colonHex(leaf.SerialNumber.Bytes()),
		"/SignatureAlgorithm":       ed25519OID,
		"/KeyUsage":                 []string{"DigitalSignature"},
	}
}

// ed25519OID is the ASN.1 object identifier of Ed25519 signatures, as the schema names a certificate's algorithm.
const ed25519OID = "1.3.101.112"

// colonHex is b as the schema writes a fingerprint or serial: upper-case hex pairs between colons.
func colonHex(b []byte) string {
	pairs := make([]string, len(b))
	for i, x := range b {
		pairs[i] = fmt.Sprintf("%02X", x)
	}
	return strings.Join(pairs, ":")
}

// shown is what the parts show at path as snap holds them: each measurement and summary that is not as captured, the
// certificate the test CA issued the part, or none while it is missing, and each form of a symptom standing, a later
// symptom's winning at a place two show.
func (a *attest) shown(path string, snap machine.Instant) []controller.Property {
	at := map[string]any{}
	for _, m := range a.parts {
		if path != m.integrity && path != m.cert && !slices.ContainsFunc(m.shows, func(f form) bool { return f.path == path }) {
			continue
		}
		r := a.read(m, snap)
		if path == m.integrity && !r.asCaptured {
			ms, sum := m.digests(r)
			for i, x := range m.ms {
				at[x.pointer] = base64.StdEncoding.EncodeToString(ms[i])
			}
			if sum != nil {
				at[m.summary.pointer] = base64.StdEncoding.EncodeToString(sum)
			}
		}
		if path == m.cert && m.cert != "" {
			switch {
			case r.missing:
				at[certificateString] = ""
			case a.at.CA != nil:
				at[certificateString] = string(a.device(m, r.serial).Chain())
			}
			if a.at.CA != nil {
				maps.Copy(at, described(a.device(m, r.serial)))
			}
		}
		for _, symptom := range platform.Symptoms {
			if !a.at.Armed.stands(m.id, symptom, r.serial) {
				continue
			}
			for _, f := range m.shows {
				if f.symptom == symptom && f.path == path {
					at[f.pointer] = f.value
				}
			}
		}
	}
	var out []controller.Property
	for _, p := range slices.Sorted(maps.Keys(at)) {
		v, _ := json.Marshal(at[p])
		out = append(out, controller.Property{Pointer: p, Value: v})
	}
	return out
}

// device is the part's device under the test CA as it holds serial, drawn once for each serial it holds.
func (a *attest) device(m *measured, serial string) *testca.Device {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dev == nil || m.serial != serial {
		m.dev, m.serial = a.at.CA.Device(a.at.Node, m.id, serial), serial
	}
	return m.dev
}

// signedRequest is a signed-measurements action's parameters: the requester's nonce, nil where none is given, the slot,
// and the indices asked, nil where none are named.
type signedRequest struct {
	nonce   []byte
	slot    int
	indices []int
}

// parseSigned reads the action's parameters, each optional: a refusal names the one out of its form, by its verdict.
func parseSigned(props []controller.Property) (signedRequest, controller.ActionOutcome) {
	var req signedRequest
	refused := func(v controller.Verdict, name string) (signedRequest, controller.ActionOutcome) {
		return signedRequest{}, controller.ActionOutcome{Verdict: v, Property: name}
	}
	for _, p := range props {
		name := strings.TrimPrefix(p.Pointer, "/")
		if string(p.Value) == "null" && slices.Contains([]string{"Nonce", "SlotId", "MeasurementIndices"}, name) {
			return refused(controller.TypeError, name)
		}
		switch name {
		case "Nonce":
			var s string
			if json.Unmarshal(p.Value, &s) != nil {
				return refused(controller.TypeError, name)
			}
			b, err := hex.DecodeString(s)
			if err != nil || len(b) != nonceSize {
				return refused(controller.FormatError, name)
			}
			req.nonce = b
		case "SlotId":
			n, ok := small(p.Value)
			if !ok {
				return refused(controller.TypeError, name)
			}
			req.slot = n
		case "MeasurementIndices":
			var raw []json.RawMessage
			if json.Unmarshal(p.Value, &raw) != nil || len(raw) > allIndices {
				return refused(controller.TypeError, name)
			}
			if len(raw) == 0 {
				return refused(controller.FormatError, name)
			}
			req.indices = []int{}
			for _, v := range raw {
				n, ok := small(v)
				if !ok {
					return refused(controller.TypeError, name)
				}
				req.indices = append(req.indices, n)
			}
		default:
			return refused(controller.Malformed, "")
		}
	}
	return req, controller.ActionOutcome{Verdict: controller.Passed}
}

// small is v as an integer; false for any other JSON, null included.
func small(v json.RawMessage) (int, bool) {
	var n *int
	if json.Unmarshal(v, &n) != nil || n == nil {
		return 0, false
	}
	return *n, true
}

// action answers the signed-measurements action of a part, where the node runs the test CA: the measurements asked,
// as the part reads them, signed by its device.
func (a *attest) action(path string, props []controller.Property, snap machine.Instant) controller.ActionOutcome {
	i := slices.IndexFunc(a.parts, func(m *measured) bool { return m.action != "" && m.action == path })
	// A part with no certificate captured has none for a requester to check a signature by, so it signs nothing.
	if i < 0 || a.at.CA == nil || a.parts[i].cert == "" {
		return controller.ActionOutcome{}
	}
	m := a.parts[i]
	req, acted := parseSigned(props)
	if acted.Verdict != controller.Passed {
		return acted
	}
	if req.slot != m.slot {
		return controller.ActionOutcome{Verdict: controller.NotInList, Property: "SlotId"}
	}
	asked, ok := m.asked(req.indices)
	if !ok {
		return controller.ActionOutcome{Verdict: controller.NotInList, Property: "MeasurementIndices"}
	}
	r := a.read(m, snap)
	d := a.device(m, r.serial)
	now := strconv.FormatInt(snap.Now().UnixNano(), 10)
	if req.nonce == nil {
		req.nonce = expand(framing.Message("nonce", m.id, now), nonceSize)
	}
	ms, _ := m.digests(r)
	blocks := make([]block, len(asked))
	for i, at := range asked {
		blocks[i] = block{index: m.ms[at].index, kind: m.ms[at].kind, digest: ms[at]}
	}
	nonces := func(i int) []byte {
		return expand(framing.Message("responder", m.id, r.serial, string(req.nonce), now, strconv.Itoa(i)), nonceSize)
	}
	evidence := signedMeasurements(m.meas, blocks, req.indices == nil || req.indices[0] == allIndices, req.nonce,
		m.slot, nonces, d.Sign)
	out := map[string]any{"SignedMeasurements": base64.StdEncoding.EncodeToString(evidence), "Version": "1.2",
		"HashingAlgorithm": hashAlgorithm, "SigningAlgorithm": signAlgorithm}
	if !r.missing {
		out["Certificate"] = map[string]string{"@odata.id": m.cert}
	}
	body, _ := json.Marshal(out)
	return controller.ActionOutcome{Verdict: controller.Passed, Body: body}
}

// asked is the positions in m.ms of the indices asked, every one where none are named or 255 alone is: false where
// one is not the part's, or is given twice, or 255 is given beside others.
func (m *measured) asked(indices []int) ([]int, bool) {
	if indices == nil || len(indices) == 1 && indices[0] == allIndices {
		out := make([]int, len(m.ms))
		for i := range out {
			out[i] = i
		}
		return out, true
	}
	var out []int
	for _, n := range indices {
		i := slices.IndexFunc(m.ms, func(x measurement) bool { return x.index == n })
		if i < 0 || slices.Contains(out, i) {
			return nil, false
		}
		out = append(out, i)
	}
	return out, true
}
