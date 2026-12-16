// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/testing/spdmtest"
)

// signedBy is the transcript of asking for blocks, all or one by one, signed by key.
func signedBy(key ed25519.PrivateKey, meas uint32, blocks []block, all bool, nonce []byte, slot int) []byte {
	responder := func(i int) []byte { return bytes.Repeat([]byte{byte(0xa0 + i)}, nonceSize) }
	return signedMeasurements(meas, blocks, all, nonce, slot, responder,
		func(m []byte) []byte { return ed25519.Sign(key, m) })
}

func asRead(blocks []block) []spdmtest.Block {
	out := make([]spdmtest.Block, len(blocks))
	for i, b := range blocks {
		out[i] = spdmtest.Block{Index: b.index, Type: b.kind, Digest: b.digest}
	}
	return out
}

func sameBlock(a, b spdmtest.Block) bool {
	return a.Index == b.Index && a.Type == b.Type && bytes.Equal(a.Digest, b.Digest)
}

func TestSignedMeasurements(t *testing.T) {
	t.Parallel()
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	pub := key.Public().(ed25519.PublicKey)
	nonce := bytes.Repeat([]byte{0x5a}, nonceSize)
	one := block{index: 1, kind: 1, digest: bytes.Repeat([]byte{1}, 48)}
	two := block{index: 2, kind: 3, digest: bytes.Repeat([]byte{2}, 48)}
	for _, c := range []struct {
		name  string
		all   bool
		slot  int
		asked []int
		read  []block
	}{
		{"all in one request, in index order", true, 0, []int{255}, []block{one, two}},
		{"each in its own request, as asked, the last signed", false, 0, []int{2, 1}, []block{two, one}},
		{"in slot 7", true, 7, []int{255}, []block{one, two}},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw := signedBy(key, 0x04, []block{two, one}, c.all, nonce, c.slot)
			e, err := spdmtest.Read(raw, pub)
			if err != nil || e.MeasurementHash != 0x04 || !slices.Equal(e.Asked, c.asked) || !bytes.Equal(e.Nonce, nonce) ||
				e.Slot != c.slot || !slices.EqualFunc(e.Blocks, asRead(c.read), sameBlock) {
				t.Fatalf("read %+v (%v), want %v asked in slot %d, the blocks %+v", e, err, c.asked, c.slot, c.read)
			}
			if slices.ContainsFunc(e.Responder[1:], func(n []byte) bool { return bytes.Equal(n, e.Responder[0]) }) {
				t.Error("two responses hold one responder nonce")
			}
			for i := range raw {
				tampered := bytes.Clone(raw)
				tampered[i] ^= 1
				if _, err := spdmtest.Read(tampered, pub); err == nil {
					t.Fatalf("a transcript changed at byte %d still reads", i)
				}
			}
		})
	}
	t.Run("the largest response, within the sizes advertised", func(t *testing.T) {
		var blocks []block
		for i := 1; i <= maxIndex; i++ {
			blocks = append(blocks, block{index: i, kind: 1, digest: bytes.Repeat([]byte{byte(i)}, 64)})
		}
		if _, err := spdmtest.Read(signedBy(key, 0x08, blocks, true, nonce, 0), pub); err != nil {
			t.Errorf("all %d SHA-512 blocks read as %v", maxIndex, err)
		}
	})
}

func TestKindOf(t *testing.T) {
	t.Parallel()
	for typ, want := range map[string]int{"": 1, "ImmutableROM": 0, "MutableFirmware": 1, "HardwareConfiguration": 2,
		"FirmwareConfiguration": 3, "MeasurementManifest": 4, "MutableFirmwareVersion": 6,
		"MutableFirmwareSecurityVersionNumber": 7} {
		if got, ok := kindOf(typ); !ok || got != want {
			t.Errorf("kindOf(%q) = %d, %v; want %d", typ, got, ok, want)
		}
	}
	// Device mode is a raw bit stream in SPDM 1.2, and the last three types are not SPDM 1.2's.
	for _, typ := range []string{"Firmware", "StructuredDebugDeviceMode", "DebugAndDeviceMode", "HashExtendMeasurement",
		"Informational", "StructuredMeasurementManifest"} {
		if _, ok := kindOf(typ); ok {
			t.Errorf("%s has a kind", typ)
		}
	}
}

// paramsOf is a JSON object's members as the controller hands them to an action.
func paramsOf(body []byte) ([]controller.Property, bool) {
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil {
		return nil, false
	}
	var out []controller.Property
	for name, v := range members {
		out = append(out, controller.Property{Pointer: "/" + name, Value: v})
	}
	return out, true
}

func TestParseSigned(t *testing.T) {
	t.Parallel()
	indices := func(n int) string { return "[" + strings.TrimSuffix(strings.Repeat("1,", n), ",") + "]" }
	for body, want := range map[string]controller.Verdict{
		`{"SlotId":null}`: controller.TypeError, `{"Nonce":null}`: controller.TypeError,
		`{"MeasurementIndices":null}`: controller.TypeError, `{"MeasurementIndices":[null]}`: controller.TypeError,
		`{"MeasurementIndices":` + indices(256) + `}`: controller.TypeError,
		`{"MeasurementIndices":` + indices(255) + `}`: controller.Passed,
	} {
		props, _ := paramsOf([]byte(body))
		if _, got := parseSigned(props); got.Verdict != want {
			t.Errorf("%.60s: %v, want %v", body, got.Verdict, want)
		}
	}
}

// FuzzSignedMeasurements encodes any blocks a part may sign: a requester reads back each block, in index order where
// all are asked, the nonce and the slot, and the signature verifies.
func FuzzSignedMeasurements(f *testing.F) {
	f.Add([]byte{1, 2}, 48, []byte("nonce-nonce-nonce-nonce-nonce-12"), 0, true)
	f.Add([]byte{2, 1}, 48, []byte("nonce-nonce-nonce-nonce-nonce-12"), 0, false)
	f.Add([]byte{254}, 64, []byte("nonce-nonce-nonce-nonce-nonce-12"), 7, false)
	f.Add([]byte{9, 3, 200}, 32, []byte("nonce-nonce-nonce-nonce-nonce-12"), 3, true)
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, ed25519.SeedSize))
	meas := map[int]uint32{32: 0x02, 48: 0x04, 64: 0x08}
	f.Fuzz(func(t *testing.T, indices []byte, size int, nonce []byte, slot int, all bool) {
		if len(indices) == 0 || len(nonce) != nonceSize || slot < 0 || slot > maxSlot || meas[size] == 0 {
			return
		}
		var blocks []block
		for i, n := range indices {
			if n == 0 || n > maxIndex || slices.ContainsFunc(blocks, func(b block) bool { return b.index == int(n) }) {
				return
			}
			blocks = append(blocks, block{index: int(n), kind: i % 8, digest: bytes.Repeat([]byte{n}, size)})
		}
		want := slices.Clone(blocks)
		if all {
			slices.SortFunc(want, func(a, b block) int { return a.index - b.index })
		}
		e, err := spdmtest.Read(signedBy(key, meas[size], blocks, all, nonce, slot), key.Public().(ed25519.PublicKey))
		if err != nil || !slices.EqualFunc(e.Blocks, asRead(want), sameBlock) || !bytes.Equal(e.Nonce, nonce) ||
			e.Slot != slot {
			t.Fatalf("read %+v (%v)", e, err)
		}
	})
}

// FuzzParseSigned reads any parameters: what passes is a 32-byte nonce or none, and some indices or none; what is
// refused names the parameter out of its form, or none for a member of no parameter; a null is of no parameter's type.
func FuzzParseSigned(f *testing.F) {
	nonce := `"` + strings.Repeat("ab", nonceSize) + `"`
	for _, b := range []string{`{}`, `{"Nonce":` + nonce + `}`, `{"Nonce":` + nonce + `,"SlotId":0,"MeasurementIndices":[2]}`,
		`{"MeasurementIndices":[1,2]}`, `{"MeasurementIndices":[255]}`, `{"Nonce":"abab"}`, `{"Nonce":7}`,
		`{"SlotId":-1}`, `{"SlotId":"0"}`, `{"MeasurementIndices":[]}`, `{"MeasurementIndices":[256]}`,
		`{"MeasurementIndices":1}`, `{"Measurements":[1]}`, `{"SlotId":1e2}`, `{"MeasurementIndices":[1.0]}`,
		`{"SlotId":null}`, `{"MeasurementIndices":[null]}`} {
		f.Add([]byte(b))
	}
	names := []string{"Nonce", "SlotId", "MeasurementIndices"}
	f.Fuzz(func(t *testing.T, body []byte) {
		props, ok := paramsOf(body)
		if !ok {
			return
		}
		req, acted := parseSigned(props)
		switch acted.Verdict {
		case controller.Passed:
			if req.nonce != nil && len(req.nonce) != nonceSize || req.indices != nil && len(req.indices) == 0 ||
				slices.ContainsFunc(props, func(p controller.Property) bool { return string(p.Value) == "null" }) {
				t.Fatalf("%s passed as %+v", body, req)
			}
		case controller.Malformed:
			if acted.Property != "" {
				t.Fatalf("%s refused as malformed naming %q", body, acted.Property)
			}
		default:
			if !slices.Contains(names, acted.Property) {
				t.Fatalf("%s refused as %v naming %q", body, acted.Verdict, acted.Property)
			}
		}
	})
}
