// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// canary marks the bytes a hostile snapshot plants; no error may quote it.
const canary = "Zq7Canary"

var sentinels = []error{machine.ErrFormat, machine.ErrTooLarge, machine.ErrSnapshot, machine.ErrPlatform}

// restoreRig is the powered rig with an image staged and the host part way through powering off, and its
// snapshot.
func restoreRig(t testing.TB) (*machine.Core, *clock.Driven, []byte) {
	t.Helper()
	m, clk := driven(t, rigOpts{seed: 7, delays: map[string]machine.Delays{"host": {Off: 3 * time.Second}}})
	applied(t, m, stageImage("gpu1", "2.0"), hostOff)
	clk.Advance(time.Second)
	return m, clk, saved(t, m)
}

func rigKeys(t testing.TB, m machine.Machine) []statekey.Key {
	return append(keysOf(powered(), allBatches(t, m)), gpuStaged)
}

// mutate decodes a snapshot, lets f change it, and encodes it again.
func mutate(t testing.TB, blob []byte, f func(map[string]any)) []byte {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(blob))
	d.UseNumber()
	var v map[string]any
	if err := d.Decode(&v); err != nil {
		t.Fatalf("the snapshot is not one JSON object: %v", err)
	}
	if f != nil {
		f(v)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// withText is blob with the text of key's entry set to text.
func withText(t testing.TB, blob []byte, key statekey.Key, text string) []byte {
	t.Helper()
	return mutate(t, blob, func(v map[string]any) { entry(v, key)["text"] = text })
}

func stateOf(v map[string]any) map[string]any { return v["state"].(map[string]any) }

func entry(v map[string]any, key statekey.Key) map[string]any {
	return stateOf(v)[key.String()].(map[string]any)
}

func transition(v map[string]any) map[string]any { return v["scheduled"].([]any)[0].(map[string]any) }

// refused requires err to wrap one of want, to be short plain text that quotes nothing planted, and the
// machine to be as it was.
func refused(t testing.TB, m *machine.Core, err error, before []byte, seq uint64, want ...error) {
	t.Helper()
	if err == nil {
		t.Fatal("restored")
	}
	if !slices.ContainsFunc(want, func(e error) bool { return errors.Is(err, e) }) {
		t.Errorf("Restore = %v, want one of %v", err, want)
	}
	msg := err.Error()
	if strings.Contains(msg, canary) || strings.ContainsAny(msg, "\"'`0123456789") || len(msg) > 300 ||
		strings.ContainsFunc(msg, func(r rune) bool { return r > unicode.MaxASCII || !unicode.IsPrint(r) }) {
		t.Errorf("Restore = %q: quotes the snapshot, or is long or not plain", msg)
	}
	if after := saved(t, m); !bytes.Equal(after, before) || m.View().Seq() != seq {
		t.Errorf("a refused restore changed the machine:\n%s\n%s", before, after)
	}
}

type outcome struct {
	results []machine.Result
	batches []machine.Batch
}

// tail runs on from a snapshot's instant, with every sequence number taken out so two machines compare.
func tail(t testing.TB, m *machine.Core, clk *clock.Driven) outcome {
	t.Helper()
	seq := m.View().Seq()
	clk.Advance(2 * time.Second)
	var o outcome
	for _, c := range []machine.Command{stageImage("gpu1", "3.0"), feedOff, hostOn} {
		o.results = append(o.results, m.Do(c))
	}
	for _, b := range since(t, m, seq) {
		o.batches = append(o.batches, batch(b.Cause, b.At, changes(b)...))
	}
	return o
}

func TestSnapshotRestore(t *testing.T) {
	t.Run("T-MODEL-073", func(t *testing.T) {
		m1, clk1, blob := restoreRig(t)
		keys := rigKeys(t, m1)
		want := read(m1.View(), keys...)
		tail1 := tail(t, m1, clk1)
		if len(tail1.batches) < 3 {
			t.Fatalf("the run on from the snapshot published %+v, want the transition and two commands", tail1.batches)
		}
		t.Run("a new machine restored from it holds its state and answers the same", func(t *testing.T) {
			clk2 := clock.NewDriven(epoch.Add(time.Second))
			m2 := build(t, rigOpts{clk: clk2, state: dark(), seed: 9,
				delays: map[string]machine.Delays{"host": {Off: 3 * time.Second}}})
			mustRestore(t, m2, blob)
			if got := read(m2.View(), keys...); !reflect.DeepEqual(got, want) {
				t.Errorf("restored %+v\nwant %+v", got, want)
			}
			if again := saved(t, m2); !bytes.Equal(again, blob) {
				t.Errorf("saved again it differs, seed and transitions included:\n%s\n%s", again, blob)
			}
			if tail2 := tail(t, m2, clk2); !reflect.DeepEqual(tail2, tail1) {
				t.Errorf("after restore the machine answers\n%+v\nwhere the original answered\n%+v", tail2, tail1)
			}
		})
		t.Run("a running machine restored from it publishes the change as one batch and resumes its transition",
			func(t *testing.T) {
				seq := m1.View().Seq()
				mustRestore(t, m1, blob)
				if got := read(m1.View(), keys...); !reflect.DeepEqual(got, want) {
					t.Errorf("restored %+v\nwant %+v", got, want)
				}
				b := since(t, m1, seq)
				if len(b) != 1 || !reflect.DeepEqual(b[0].Cause, machine.Command{From: operator}) ||
					b[0].Events[0].Seq != seq+1 {
					t.Fatalf("restore published %+v, want one operator batch from %d", b, seq+1)
				}
				if msg := whole(m1, powered()); msg != "" {
					t.Error(msg)
				}
				seq = m1.View().Seq()
				clk1.Advance(time.Second)
				if b := since(t, m1, seq); len(b) != 0 {
					t.Fatalf("the restored transition ended early: %+v", b)
				}
				clk1.Advance(time.Second)
				b = since(t, m1, seq)
				if len(b) != 1 || !reflect.DeepEqual(b[0].Cause, hostOffEnds) || !b[0].At.Equal(clk1.Now()) {
					t.Errorf("after the snapshot's remaining 2s: %+v, want the power-off to end at %v", b, clk1.Now())
				}
			})
	})
	t.Run("a snapshot of another platform is refused", func(t *testing.T) {
		m, _, blob := restoreRig(t)
		other := build(t, rigOpts{})
		if err := other.Restore(bytes.NewReader(blob)); err != nil {
			t.Fatalf("a snapshot of the same platform: %v", err)
		}
		before, seq := saved(t, m), m.View().Seq()
		bad := mutate(t, blob, func(v map[string]any) { v["sku"] = canary })
		refused(t, m, m.Restore(bytes.NewReader(bad)), before, seq, machine.ErrPlatform)
	})
	t.Run("a stopped machine restores nothing", func(t *testing.T) {
		m, _, blob := restoreRig(t)
		mustDo(t, m, stageImage("gpu1", "9.9"), machine.Applied)
		m.Stop()
		r := &endless{head: blob}
		if err := m.Restore(r); !errors.Is(err, machine.ErrStopped) || r.n != 0 {
			t.Errorf("Restore after Stop = %v having read %d bytes, want the writer stopped and nothing read", err, r.n)
		}
		if err := m.Restore(bytes.NewReader(blob)); !errors.Is(err, machine.ErrStopped) {
			t.Errorf("Restore after Stop = %v, want the writer stopped", err)
		}
		wantValue(t, m, gpuStaged, "9.9", "the stopped machine unchanged")
	})
}

func TestFormat(t *testing.T) {
	t.Run("T-MODEL-225", func(t *testing.T) {
		m, clk, blob := restoreRig(t)
		mustDo(t, m, stageImage("gpu1", "9.9"), machine.Applied)
		before, seq := saved(t, m), m.View().Seq()
		for name, f := range map[string]func(map[string]any){
			"format 1":                     func(v map[string]any) { v["format"] = 1 },
			"no format":                    func(v map[string]any) { delete(v, "format") },
			"format as text":               func(v map[string]any) { v["format"] = "3" },
			"format 1 with new fields":     func(v map[string]any) { v["format"] = 1; v[canary] = map[string]any{"x": 1} },
			"format 1 of another platform": func(v map[string]any) { v["format"] = 1; v["sku"] = canary },
			"format 3.0":                   func(v map[string]any) { v["format"] = json.Number("3.0") },
			"format 3e0":                   func(v map[string]any) { v["format"] = json.Number("3e0") },
			"format 4":                     func(v map[string]any) { v["format"] = 4 },
			"format 0":                     func(v map[string]any) { v["format"] = 0 },
			"format -1":                    func(v map[string]any) { v["format"] = -1 },
			"format null":                  func(v map[string]any) { v["format"] = nil },
			"format nested past the depth": func(v map[string]any) { v["format"] = []any{[]any{[]any{1}}} },
		} {
			t.Run(name, func(t *testing.T) {
				refused(t, m, m.Restore(bytes.NewReader(mutate(t, blob, f))), before, seq, machine.ErrFormat)
			})
		}
		t.Run("a repeated format", func(t *testing.T) {
			canon := mutate(t, blob, nil)
			if !bytes.HasPrefix(canon, []byte(`{"format":3,`)) {
				t.Fatalf("canonical snapshot %s", canon)
			}
			twice := append([]byte(`{"format":3,"format":3,`), canon[len(`{"format":3,`):]...)
			refused(t, m, m.Restore(bytes.NewReader(twice)), before, seq, machine.ErrFormat, machine.ErrSnapshot)
		})
		t.Run("format 1 over the size limit", func(t *testing.T) {
			big := mutate(t, blob, func(v map[string]any) { v["format"] = 1; v[canary] = strings.Repeat("x", 1<<12) })
			defer machine.SetLimits(len(big)-1, 1<<20, 1<<20)()
			refused(t, m, m.Restore(bytes.NewReader(big)), before, seq, machine.ErrTooLarge)
		})
		t.Run("the refusals left the pending transition armed", func(t *testing.T) {
			clk.Advance(2 * time.Second)
			if b := since(t, m, seq); len(b) != 1 || !reflect.DeepEqual(b[0].Cause, hostOffEnds) {
				t.Errorf("after the transition's due time: %+v, want the power-off to end", b)
			}
		})
		for _, format := range []int{3, 2} {
			t.Run(fmt.Sprintf("format %d restores", format), func(t *testing.T) {
				mustDo(t, m, stageImage("gpu1", "9.9"), machine.Applied)
				mustRestore(t, m, mutate(t, blob, func(v map[string]any) {
					delete(v, "setup") // which the one before has not
					v["format"] = format
				}))
				if v := read(m.View(), gpuStaged, hostPower); v[gpuStaged] != valid("2.0") ||
					v[hostPower] != valid(statekey.PoweringOff) || !m.Frozen() {
					t.Errorf("restored %+v, want the snapshot's state in a machine that has booted", v)
				}
				if again := saved(t, m); !bytes.Contains(again, []byte(`"format":3,`)) {
					t.Errorf("saved again it is %s", again)
				}
			})
		}
		for name, value := range map[string]any{"setup": true, "baseline": map[string]any{}} {
			t.Run("format 2 has no "+name, func(t *testing.T) {
				before, seq := saved(t, m), m.View().Seq()
				refused(t, m, m.Restore(bytes.NewReader(mutate(t, blob, func(v map[string]any) {
					delete(v, "setup")
					v["format"], v[name] = 2, value
				}))), before, seq, machine.ErrSnapshot)
			})
		}
	})
}

// hostile is every malformed snapshot the reader must refuse, built from a valid one.
func hostile(t testing.TB, blob []byte) map[string]struct {
	data []byte
	want []error
} {
	snap, bad := []error{machine.ErrSnapshot}, []error{machine.ErrSnapshot, machine.ErrFormat}
	canon := mutate(t, blob, nil)
	edit := func(f func(map[string]any)) []byte { return mutate(t, blob, f) }
	raw := func(old, new string) []byte {
		if !bytes.Contains(canon, []byte(old)) {
			t.Fatalf("the canonical snapshot lacks %q", old)
		}
		return bytes.Replace(canon, []byte(old), []byte(new), 1)
	}
	slot := func(text string) map[string]any { return map[string]any{"text": text, "validity": "valid"} }
	type c = struct {
		data []byte
		want []error
	}
	cases := map[string]c{
		"empty":             {nil, bad},
		"null":              {[]byte("null"), bad},
		"a list":            {[]byte("[]"), bad},
		"trailing data":     {append(bytes.Clone(canon), []byte(`{"`+canary+`":1}`)...), snap},
		"an unknown member": {edit(func(v map[string]any) { v[canary] = 1 }), snap},
		"an unknown member of a value": {edit(func(v map[string]any) {
			entry(v, gpuActive)[canary] = 1
		}), snap},
		"an unknown member of a transition": {edit(func(v map[string]any) { transition(v)[canary] = 1 }), snap},
		"a key the machine does not hold":   {edit(func(v map[string]any) { stateOf(v)["host."+canary] = slot("1") }), snap},
		"a slot of no component":            {edit(func(v map[string]any) { stateOf(v)[canary+".fw.active"] = slot("1") }), snap},
		"a power state that is not one":     {edit(func(v map[string]any) { entry(v, pw("nic1"))["text"] = canary }), snap},
		"a region missing":                  {edit(func(v map[string]any) { delete(stateOf(v), pw("nic1").String()) }), snap},
		"an unknown validity":               {edit(func(v map[string]any) { entry(v, gpuActive)["validity"] = canary }), snap},
		"an unknown validity of a quantity": {edit(func(v map[string]any) {
			stateOf(v)["q:x"] = map[string]any{"text": "1", "validity": canary}
		}), snap},
		"state as a list":  {edit(func(v map[string]any) { v["state"] = []any{canary} }), snap},
		"text as a number": {edit(func(v map[string]any) { entry(v, gpuActive)["text"] = 1 }), snap},
		"seed as text":     {edit(func(v map[string]any) { v["seed"] = canary }), snap},
		"a negative seed":  {edit(func(v map[string]any) { v["seed"] = json.Number("-1") }), snap},
		"a seed past the largest": {edit(func(v map[string]any) {
			v["seed"] = json.Number("18446744073709551616")
		}), snap},
		"an object for a text": {edit(func(v map[string]any) {
			entry(v, gpuActive)["text"] = map[string]any{canary: []any{1, map[string]any{"a": nil}}}
		}), snap},
		"a list for a value":    {edit(func(v map[string]any) { stateOf(v)[gpuActive.String()] = []any{[]any{canary}} }), snap},
		"a list for an instant": {edit(func(v map[string]any) { transition(v)["due"] = []any{canary} }), snap},
		"a transition of an event that ends no request": {edit(func(v map[string]any) {
			transition(v)["event"] = "ac-loss"
		}), snap},
		"the end of a reset over a power-off": {edit(func(v map[string]any) { transition(v)["event"] = "dc-cycle" }), snap},
		"nesting five thousand deep in a text": {edit(func(v map[string]any) {
			entry(v, gpuActive)["text"] = nest(5000)
		}), snap},
		"an instant that is not one":       {edit(func(v map[string]any) { v["now"] = canary }), snap},
		"transitions as an object":         {edit(func(v map[string]any) { v["scheduled"] = map[string]any{canary: 1} }), snap},
		"a transition of no computer":      {edit(func(v map[string]any) { transition(v)["target"] = canary }), snap},
		"a transition of an unknown event": {edit(func(v map[string]any) { transition(v)["event"] = canary }), snap},
		"a transition that does not end the state it is in": {edit(func(v map[string]any) {
			transition(v)["event"] = "power-on"
		}), snap},
		"a transition due before the snapshot": {edit(func(v map[string]any) {
			transition(v)["due"] = epoch.Add(-time.Hour).Format(time.RFC3339Nano)
		}), snap},
		"a transitional state that nothing ends": {edit(func(v map[string]any) { v["scheduled"] = []any{} }), snap},
		"two transitions for one computer": {edit(func(v map[string]any) {
			v["scheduled"] = append(v["scheduled"].([]any), transition(v))
		}), snap},
		"a repeated key": {raw(`"state":{`, `"state":{"`+gpuActive.String()+`":{"text":"`+canary+`","validity":"valid"},`),
			snap},
		"a repeated member": {raw(`"seed":`, `"seed":1,"seed":`), snap},
		"a key that is not valid unicode": {raw(`"state":{`, `"state":{"q:`+canary+"\xff"+`":{"text":"1","validity":"valid"},`),
			snap},
		"deep nesting": {raw(`"state":{`, `"`+canary+`":`+strings.Repeat("[", 100000)+`0`+strings.Repeat("]", 100000)+
			`,"state":{`), snap},
	}
	for i := range len(canon) {
		cases[fmt.Sprintf("truncated to %d bytes", i)] = c{canon[:i], bad}
	}
	return cases
}

// nest is a list n deep holding the canary.
func nest(n int) any {
	var v any = canary
	for range n {
		v = []any{v}
	}
	return v
}

func TestHostileSnapshots(t *testing.T) {
	t.Parallel()
	_, _, blob := restoreRig(t)
	t.Run("the canonical form of a snapshot restores", func(t *testing.T) {
		m, _, _ := restoreRig(t)
		mustRestore(t, m, mutate(t, blob, nil))
	})
	for name, h := range hostile(t, blob) {
		t.Run(name, func(t *testing.T) {
			m, _, _ := restoreRig(t)
			mustDo(t, m, stageImage("gpu1", "9.9"), machine.Applied)
			before, seq := saved(t, m), m.View().Seq()
			refused(t, m, m.Restore(bytes.NewReader(h.data)), before, seq, h.want...)
		})
	}
}

// endless is a snapshot that never ends, counting what was read of it.
type endless struct {
	head []byte
	n    int
}

func (e *endless) Read(p []byte) (int, error) {
	for i := range p {
		if e.n+i < len(e.head) {
			p[i] = e.head[e.n+i]
		} else {
			p[i] = '9'
		}
	}
	e.n += len(p)
	return len(p), nil
}

func TestSnapshotLimits(t *testing.T) {
	_, _, blob := restoreRig(t)
	canon := mutate(t, blob, nil)
	big := 1 << 30
	t.Run("bytes", func(t *testing.T) {
		defer machine.SetLimits(len(canon), big, big)()
		tryRestore(t, canon)
		defer machine.SetLimits(len(canon)-1, big, big)()
		tryRestore(t, canon, machine.ErrTooLarge)
	})
	t.Run("a snapshot that never ends is read only to the limit", func(t *testing.T) {
		const limit = 1 << 16
		defer machine.SetLimits(limit, big, big)()
		m, _, _ := restoreRig(t)
		before, seq := saved(t, m), m.View().Seq()
		r := &endless{head: []byte(`{"format":3,"sku":"rig","state":{"q:a":{"text":"`)}
		refused(t, m, m.Restore(r), before, seq, machine.ErrTooLarge)
		if r.n > 2*limit {
			t.Errorf("read %d bytes past a limit of %d", r.n, limit)
		}
	})
	t.Run("entries", func(t *testing.T) {
		var v map[string]any
		if err := json.Unmarshal(canon, &v); err != nil {
			t.Fatal(err)
		}
		n := len(stateOf(v)) + len(v["scheduled"].([]any))
		defer machine.SetLimits(big, n, big)()
		tryRestore(t, canon)
		defer machine.SetLimits(big, n-1, big)()
		tryRestore(t, canon, machine.ErrTooLarge)
	})
	t.Run("one text", func(t *testing.T) {
		long := mutate(t, blob, func(v map[string]any) {
			stateOf(v)["q:big"] = map[string]any{"text": strings.Repeat("9", 64), "validity": "valid"}
		})
		defer machine.SetLimits(big, big, 64)()
		tryRestore(t, long)
		defer machine.SetLimits(big, big, 63)()
		tryRestore(t, long, machine.ErrTooLarge)
	})
	t.Run("one text is bounded as decoded, not as written", func(t *testing.T) {
		escaped := mutate(t, blob, func(v map[string]any) {
			stateOf(v)["q:big"] = map[string]any{"text": strings.Repeat("<", 64), "validity": "valid"}
		})
		if !bytes.Contains(escaped, []byte(strings.Repeat(`\u003c`, 64))) {
			t.Fatal("the text is not written escaped, so its written length is its decoded length")
		}
		defer machine.SetLimits(big, big, 64)()
		tryRestore(t, escaped)
		defer machine.SetLimits(big, big, 63)()
		tryRestore(t, escaped, machine.ErrTooLarge)
	})
	t.Run("another version's snapshot is of another version before it is too large", func(t *testing.T) {
		other := mutate(t, blob, func(v map[string]any) {
			v["format"] = 4
			stateOf(v)["q:big"] = map[string]any{"text": strings.Repeat("9", 64), "validity": "valid"}
		})
		defer machine.SetLimits(big, big, 63)()
		tryRestore(t, other, machine.ErrFormat)
	})
	t.Run("one key", func(t *testing.T) {
		key := "q:" + strings.Repeat("k", 70)
		long := mutate(t, blob, func(v map[string]any) {
			stateOf(v)[key] = map[string]any{"text": "1", "validity": "valid"}
		})
		defer machine.SetLimits(big, big, len(key))()
		tryRestore(t, long)
		defer machine.SetLimits(big, big, len(key)-1)()
		tryRestore(t, long, machine.ErrTooLarge)
	})
	t.Run("one key is bounded as decoded, not as written", func(t *testing.T) {
		key := "q:" + strings.Repeat("k", 70)
		plain := mutate(t, blob, func(v map[string]any) {
			stateOf(v)[key] = map[string]any{"text": "1", "validity": "valid"}
		})
		escaped := bytes.Replace(plain, []byte(`"`+key+`"`), []byte(`"q:`+strings.Repeat(`\u006b`, 70)+`"`), 1)
		if bytes.Equal(escaped, plain) {
			t.Fatal("the key is not in the snapshot to write escaped")
		}
		defer machine.SetLimits(big, big, len(key))()
		tryRestore(t, escaped)
		defer machine.SetLimits(big, big, len(key)-1)()
		tryRestore(t, escaped, machine.ErrTooLarge)
	})
	t.Run("a text out of place is bounded as decoded, not as written", func(t *testing.T) {
		stray := mutate(t, blob, func(v map[string]any) { v["stray"] = strings.Repeat("<", 64) })
		if !bytes.Contains(stray, []byte(strings.Repeat(`\u003c`, 64))) {
			t.Fatal("the text is not written escaped, so its written length is its decoded length")
		}
		defer machine.SetLimits(big, big, 64)()
		tryRestore(t, stray, machine.ErrSnapshot)
		defer machine.SetLimits(big, big, 63)()
		tryRestore(t, stray, machine.ErrTooLarge)
	})
}

// calmBlob is a snapshot of the powered rig with nothing pending.
func calmBlob(t testing.TB) []byte {
	t.Helper()
	return saved(t, build(t, rigOpts{clk: clock.NewDriven(epoch.Add(time.Second))}))
}

// cycling is the rig part way through a reset of class c, taking delay, and its snapshot.
func cycling(t testing.TB, c machine.ResetClass) (*machine.Core, []byte) {
	t.Helper()
	m, clk := driven(t, rigOpts{delays: map[string]machine.Delays{"host": {Resets: map[machine.ResetClass]time.Duration{
		c: 3 * time.Second}}}})
	mustDo(t, m, reset(bmc, c), machine.Applied)
	clk.Advance(time.Second)
	return m, saved(t, m)
}

// tryRestore restores data into a fresh rig and reports the error; want nil requires it to restore.
func tryRestore(t *testing.T, data []byte, want ...error) {
	t.Helper()
	m, _, _ := restoreRig(t)
	mustDo(t, m, stageImage("gpu1", "9.9"), machine.Applied)
	before, seq := saved(t, m), m.View().Seq()
	err := m.Restore(bytes.NewReader(data))
	if want == nil {
		if err != nil {
			t.Errorf("Restore: %v", err)
		}
		return
	}
	refused(t, m, err, before, seq, want...)
}

// appendTop adds members to a snapshot's top object.
func appendTop(t testing.TB, blob []byte, members string) []byte {
	t.Helper()
	canon := mutate(t, blob, nil)
	return append(append(canon[:len(canon)-1:len(canon)-1], ","+members...), '}')
}

func TestReaderNames(t *testing.T) {
	_, _, blob := restoreRig(t)
	t.Run("a member named in another case is not that member", func(t *testing.T) {
		for name, data := range map[string][]byte{
			"State":            appendTop(t, blob, `"State":{"q:x":{"text":"1","validity":"valid"}}`),
			"state over a key": appendTop(t, blob, `"STATE":{"`+gpuActive.String()+`":{"text":"`+canary+`","validity":"valid"}}`),
			"Format":           appendTop(t, blob, `"Format":2`),
			"Platform":         appendTop(t, blob, `"Platform":"`+canary+`"`),
			"Seed":             appendTop(t, blob, `"Seed":99`),
			"Now":              appendTop(t, blob, `"Now":"2020-01-01T00:00:00Z"`),
			"Scheduled":        appendTop(t, blob, `"Scheduled":[]`),
			"Text":             mutate(t, blob, func(v map[string]any) { entry(v, gpuActive)["Text"] = canary }),
			"Validity":         mutate(t, blob, func(v map[string]any) { entry(v, gpuActive)["VALIDITY"] = "valid" }),
			"Due":              mutate(t, blob, func(v map[string]any) { transition(v)["Due"] = transition(v)["due"] }),
			"Target":           mutate(t, blob, func(v map[string]any) { transition(v)["TARGET"] = "host" }),
			"Event":            mutate(t, blob, func(v map[string]any) { transition(v)["Event"] = "power-off" }),
		} {
			t.Run(name, func(t *testing.T) { tryRestore(t, data, machine.ErrSnapshot) })
		}
	})
	t.Run("entries under a member in another case are not counted as state, and are refused", func(t *testing.T) {
		var sb strings.Builder
		for i := range 1000 {
			fmt.Fprintf(&sb, `"q:%d":{"text":"","validity":"valid"},`, i)
		}
		defer machine.SetLimits(1<<30, 100, 1<<30)()
		hidden := appendTop(t, blob, `"State":{`+strings.TrimSuffix(sb.String(), ",")+`}`)
		tryRestore(t, hidden, machine.ErrSnapshot, machine.ErrTooLarge)
	})
}

// A member the reader requires is refused missing and refused null, in each object that has them.
func TestReaderMembers(t *testing.T) {
	_, _, blob := restoreRig(t)
	calm := calmBlob(t)
	if err := build(t, rigOpts{}).Restore(bytes.NewReader(calm)); err != nil {
		t.Fatalf("the calm snapshot does not restore: %v", err)
	}
	type in = func(map[string]any) map[string]any
	top := func(v map[string]any) map[string]any { return v }
	value := func(v map[string]any) map[string]any { return entry(v, gpuActive) }
	for _, c := range []struct {
		member string
		of     in
		blob   []byte
	}{
		{"sku", top, calm}, {"state", top, calm}, {"text", value, calm}, {"due", transition, blob},
	} {
		t.Run(c.member+" missing", func(t *testing.T) {
			tryRestore(t, mutate(t, c.blob, func(v map[string]any) { delete(c.of(v), c.member) }), machine.ErrSnapshot)
		})
		t.Run(c.member+" null", func(t *testing.T) {
			tryRestore(t, mutate(t, c.blob, func(v map[string]any) { c.of(v)[c.member] = nil }), machine.ErrSnapshot)
		})
	}
}

func TestReaderInstant(t *testing.T) {
	calm := calmBlob(t)
	for _, now := range []string{canary, "2026-03-04 05:06:08", "2026-03-04T05:06:08"} {
		tryRestore(t, mutate(t, calm, func(v map[string]any) { v["now"] = now }), machine.ErrSnapshot)
	}
}

func TestReaderGrammar(t *testing.T) {
	canon := mutate(t, calmBlob(t), nil)
	raw := func(old, new string) []byte {
		if !bytes.Contains(canon, []byte(old)) {
			t.Fatalf("the canonical snapshot lacks %q", old)
		}
		return bytes.Replace(canon, []byte(old), []byte(new), 1)
	}
	for name, data := range map[string][]byte{
		"a missing comma":                raw(`,"sku"`, `"sku"`),
		"a missing colon":                raw(`"sku":`, `"sku"`),
		"a trailing comma in the object": append(bytes.Clone(canon[:len(canon)-1]), ",}"...),
		"a trailing comma in a value":    raw(`"validity":"valid"}`, `"validity":"valid",}`),
		"a trailing comma in a list":     raw(`"scheduled":[]`, `"scheduled":[1,]`),
		"a member with no value":         raw(`"seed":`, `"seed":,"x":`),
		"a single-quoted key":            raw(`"seed":`, `'seed':`),
		"a value's member repeated":      raw(`{"text":"1.0",`, `{"text":"x","text":"1.0",`),
	} {
		t.Run(name, func(t *testing.T) { tryRestore(t, data, machine.ErrSnapshot) })
	}
}

func TestReaderTransitions(t *testing.T) {
	t.Run("an event that ends nothing is refused though the power state allows it", func(t *testing.T) {
		_, blob := cycling(t, machine.DCCycle)
		tryRestore(t, blob)
		for _, ev := range []string{"ac-loss", string(machine.ControllerReset), canary} {
			t.Run(ev, func(t *testing.T) {
				tryRestore(t, mutate(t, blob, func(v map[string]any) { transition(v)["event"] = ev }), machine.ErrSnapshot)
			})
		}
	})
	t.Run("a transition of a part that is not a computer is refused", func(t *testing.T) {
		calm := saved(t, build(t, rigOpts{state: standby(), clk: clock.NewDriven(epoch.Add(time.Second))}))
		part := func(target string) []byte {
			return mutate(t, calm, func(v map[string]any) {
				entry(v, nodePower)["text"] = statekey.Main
				v["scheduled"] = []any{map[string]any{"due": epoch.Add(2 * time.Second).Format(time.RFC3339Nano),
					"target": target, "event": string(machine.DCCycle)}}
			})
		}
		tryRestore(t, part("host"))
		tryRestore(t, part("gpu1"), machine.ErrSnapshot)
	})
	t.Run("a pending reset must agree with the power state it leaves", func(t *testing.T) {
		_, host := cycling(t, machine.HostReset)
		_, dc := cycling(t, machine.DCCycle)
		tryRestore(t, host)
		tryRestore(t, mutate(t, host, func(v map[string]any) { transition(v)["event"] = string(machine.DCCycle) }),
			machine.ErrSnapshot)
		tryRestore(t, mutate(t, dc, func(v map[string]any) { transition(v)["event"] = string(machine.HostReset) }),
			machine.ErrSnapshot)
	})
	t.Run("a transition due at the snapshot's instant, or past the clock's range, is refused", func(t *testing.T) {
		_, _, blob := restoreRig(t)
		due := func(after time.Duration) []byte {
			return mutate(t, blob, func(v map[string]any) {
				transition(v)["due"] = epoch.Add(time.Second).Add(after).Format(time.RFC3339Nano)
			})
		}
		tryRestore(t, due(time.Nanosecond))
		tryRestore(t, due(0), machine.ErrSnapshot)
		tryRestore(t, due(200*365*24*time.Hour))
		over := mutate(t, blob, func(v map[string]any) { transition(v)["due"] = "2400-01-01T00:00:00Z" })
		tryRestore(t, over, machine.ErrSnapshot)
	})
}

func TestReaderLimits(t *testing.T) {
	_, _, blob := restoreRig(t)
	quantities := func(n int) []byte {
		return mutate(t, blob, func(v map[string]any) {
			for i := range n {
				stateOf(v)[fmt.Sprintf("q:%d", i)] = map[string]any{"text": "1", "validity": "valid"}
			}
		})
	}
	t.Run("a number longer than a text may be is too large", func(t *testing.T) {
		defer machine.SetLimits(1<<30, 1<<20, 64)()
		seed := func(digits int) []byte {
			return mutate(t, blob, func(v map[string]any) { v["seed"] = json.Number(strings.Repeat("1", digits)) })
		}
		tryRestore(t, seed(64), machine.ErrSnapshot)
		tryRestore(t, seed(65), machine.ErrTooLarge)
	})
	t.Run("a node holds only so many quantities", func(t *testing.T) {
		defer machine.SetQuantities(5)()
		tryRestore(t, quantities(5))
		tryRestore(t, quantities(6), machine.ErrTooLarge)
		state := powered()
		for i := range 6 {
			state[statekey.Quantity(fmt.Sprint(i))] = valid("1")
		}
		tryNew(t, "more quantities than a node holds", machine.Config{SKU: "rig", Hardware: rigHardware(),
			State: state}, false)
	})
	t.Run("a snapshot holds no more entries than the node's keys, its transitions and its quantities", func(t *testing.T) {
		defer machine.SetQuantities(0)()
		defer machine.SetSettings(0)()
		defer machine.SetMedia(0)()
		defer machine.SetCables(0)()
		defer machine.SetLinksDown(0)()
		defer machine.SetAlarmFits(0)()
		// the rig's regions, its computer's boot progress stamp, count of resets and clock offset, its slots, an absent, a dark,
		// a fallback and a misseat fault, a health, a health kept and a mark of a new one per part, its computer's mailbox, and
		// that computer's transitions,
		// what an operator's alarm may keep, the health given of each part and both of its computer, and the alarms themselves
		const limit = 13 + 7 + 7*9 + 10 + 3 + (9 + 2) + platform.MaxAlarms
		keys := func(n int) []byte {
			return mutate(t, blob, func(v map[string]any) {
				for i := range n - len(stateOf(v)) - 1 {
					stateOf(v)[fmt.Sprintf("host.%d", i)] = map[string]any{"text": "1", "validity": "valid"}
				}
			})
		}
		tryRestore(t, keys(limit), machine.ErrSnapshot)
		tryRestore(t, keys(limit+1), machine.ErrTooLarge)
		// Each cable that its computer may have out, and each port whose link may be down, is room for one more, and for what
		// each alarm may hold and wait for by it.
		const each = 1 + 2*platform.MaxAlarms
		defer machine.SetCables(2)()
		defer machine.SetLinksDown(3)()
		tryRestore(t, keys(limit+5*each), machine.ErrSnapshot)
		tryRestore(t, keys(limit+5*each+1), machine.ErrTooLarge)
	})
	t.Run("nesting past the limit stops the read before the format is known", func(t *testing.T) {
		two := mutate(t, blob, func(v map[string]any) { v["format"] = 1 })
		lead2 := func(member string) []byte { return append([]byte(`{`+member+`,`), two[1:]...) }
		tryRestore(t, lead2(`"`+canary+`":[[1]]`), machine.ErrFormat)
		tryRestore(t, lead2(`"`+canary+`":[[[1]]]`), machine.ErrSnapshot)
	})
	t.Run("once the format is known to be another, every refusal is the format's", func(t *testing.T) {
		two := mutate(t, blob, func(v map[string]any) { v["format"] = 1 })
		if !bytes.HasPrefix(two, []byte(`{"format":1,`)) {
			t.Fatalf("snapshot %s", two)
		}
		for name, data := range map[string][]byte{
			"nesting past the limit": appendTop(t, two, `"`+canary+`":[[[1]]]`),
			"a repeated member":      appendTop(t, two, `"seed":1`),
			"a broken tail":          append(bytes.Clone(two[:len(two)-1]), `,"x"`...),
		} {
			t.Run(name, func(t *testing.T) { tryRestore(t, data, machine.ErrFormat) })
		}
	})
}

func TestSnapshots(t *testing.T) {
	t.Run("a snapshot held across a command and a clock step does not change", func(t *testing.T) {
		m, clk := driven(t, rigOpts{})
		held := m.View()
		keys := append(rigKeys(t, m), gpuStaged)
		before, seq, now := read(held, keys...), held.Seq(), held.Now()
		if !reflect.DeepEqual(before, powered()) {
			t.Fatalf("a new machine's snapshot holds %+v", before)
		}
		mustDo(t, m, stageImage("gpu1", "2.0"), machine.Applied)
		clk.Advance(time.Second)
		if got := read(held, keys...); !reflect.DeepEqual(got, before) || held.Seq() != seq || !held.Now().Equal(now) {
			t.Errorf("the held snapshot moved: %+v at %d, %v", got, held.Seq(), held.Now())
		}
		if fresh := m.View(); fresh.Seq() == seq || read(fresh, gpuStaged)[gpuStaged] != valid("2.0") {
			t.Errorf("a fresh snapshot at %d does not show the command", fresh.Seq())
		}
	})
	t.Run("Save applies a transition due by now before it writes, and what it writes restores", func(t *testing.T) {
		for _, c := range []struct {
			at      time.Duration
			pending int
		}{{3*time.Second - time.Nanosecond, 1}, {3 * time.Second, 0}} {
			lag := &laggard{now: epoch}
			m := build(t, rigOpts{clk: lag, state: standby(), delays: map[string]machine.Delays{"host": {On: 3 * time.Second}}})
			mustDo(t, m, hostOn, machine.Applied)
			lag.set(epoch.Add(c.at))
			blob := saved(t, m)
			var v struct {
				Scheduled []any `json:"scheduled"`
			}
			if err := json.Unmarshal(blob, &v); err != nil || len(v.Scheduled) != c.pending {
				t.Errorf("at %v the snapshot holds %d transitions (%v), want %d", c.at, len(v.Scheduled), err, c.pending)
			}
			fresh := build(t, rigOpts{clk: &laggard{now: epoch.Add(c.at)}, state: standby()})
			if err := fresh.Restore(bytes.NewReader(blob)); err != nil {
				t.Errorf("at %v the snapshot does not restore: %v", c.at, err)
			}
		}
	})
	t.Run("a restore refused late leaves the pending transition armed", func(t *testing.T) {
		m, clk, blob := restoreRig(t)
		mustDo(t, m, stageImage("gpu1", "9.9"), machine.Applied)
		before, seq := saved(t, m), m.View().Seq()
		bad := mutate(t, blob, func(v map[string]any) { transition(v)["target"] = canary })
		refused(t, m, m.Restore(bytes.NewReader(bad)), before, seq, machine.ErrSnapshot)
		clk.Advance(2 * time.Second)
		if b := since(t, m, seq); len(b) != 1 || !reflect.DeepEqual(b[0].Cause, hostOffEnds) {
			t.Errorf("after the due time %+v, want the power-off to end", b)
		}
	})
	t.Run("a restore over a pending transition cancels it", func(t *testing.T) {
		m, clk, _ := restoreRig(t)
		calm := build(t, rigOpts{clk: clock.NewDriven(epoch.Add(time.Second))})
		mustRestore(t, m, saved(t, calm))
		seq := m.View().Seq()
		clk.Advance(5 * time.Second)
		nothingPublished(t, m, seq, "a transition the restore replaced")
	})
	t.Run("a restore removes what the snapshot lacks, with an event for each", func(t *testing.T) {
		m, _, _ := restoreRig(t)
		calm := build(t, rigOpts{clk: clock.NewDriven(epoch.Add(time.Second))})
		seq := m.View().Seq()
		mustRestore(t, m, saved(t, calm))
		oneBatch(t, m, seq, machine.Change{Key: gpuStaged, Gone: true}, set(hostPower, statekey.PowerOn))
	})
	t.Run("restoring the state the machine holds publishes nothing", func(t *testing.T) {
		m, _, blob := restoreRig(t)
		seq := m.View().Seq()
		mustRestore(t, m, blob)
		if b := since(t, m, seq); len(b) != 0 || seq == 0 {
			t.Errorf("an identical restore published %+v", b)
		}
	})
	t.Run("every seed survives a save and a restore", func(t *testing.T) {
		for _, seed := range []uint64{math.MaxUint64, 7} {
			src := build(t, rigOpts{seed: seed})
			blob := saved(t, src)
			d := json.NewDecoder(bytes.NewReader(blob))
			d.UseNumber()
			var v struct{ Seed json.Number }
			if err := d.Decode(&v); err != nil || v.Seed.String() != strconv.FormatUint(seed, 10) {
				t.Errorf("the snapshot %s holds seed %q (%v), want %d", blob, v.Seed, err, seed)
			}
			dst := build(t, rigOpts{seed: 0})
			mustRestore(t, dst, blob)
			if again := saved(t, dst); !bytes.Equal(again, blob) {
				t.Errorf("seed %d did not survive:\n%s\n%s", seed, blob, again)
			}
		}
	})
	t.Run("a value that is not valid restores as it was", func(t *testing.T) {
		m, _, blob := restoreRig(t)
		q := statekey.Quantity("gpu1.temp0")
		withQ := mutate(t, blob, func(v map[string]any) {
			stateOf(v)[q.String()] = map[string]any{"text": "", "validity": string(machine.Unpowered)}
		})
		mustRestore(t, m, withQ)
		if v, ok := m.View().Value(q); !ok || v.Validity != machine.Unpowered {
			t.Errorf("restored %+v %v, want the quantity unpowered", v, ok)
		}
	})
	t.Run("transitions armed in either order save the same", func(t *testing.T) {
		delays := map[string]machine.Delays{"host": {On: 2 * time.Second}, "arm": {On: 3 * time.Second}}
		var blobs [][]byte
		for _, order := range [][]machine.Command{{hostOn, armOn}, {armOn, hostOn}} {
			m := build(t, rigOpts{hw: twinHardware(), state: twinOff(), delays: delays})
			for _, c := range order {
				mustDo(t, m, c, machine.Applied)
			}
			blobs = append(blobs, saved(t, m))
		}
		if !bytes.Equal(blobs[0], blobs[1]) {
			t.Errorf("two saves of one state differ:\n%s\n%s", blobs[0], blobs[1])
		}
	})
	t.Run("Save reports a writer that fails, and changes nothing", func(t *testing.T) {
		m, _, blob := restoreRig(t)
		seq := m.View().Seq()
		if err := m.Save(failing{}, nil); err == nil {
			t.Error("Save to a failing writer succeeded")
		}
		if again := saved(t, m); !bytes.Equal(again, blob) || m.View().Seq() != seq {
			t.Error("a failed save changed the machine")
		}
	})
	t.Run("every save taken while others restore and write restores into a new machine", func(t *testing.T) {
		m, _, blob := restoreRig(t)
		var wg sync.WaitGroup
		var mu sync.Mutex
		var blobs [][]byte
		var errs []error
		wg.Go(func() {
			for i := range 200 {
				m.Do(stageImage("gpu1", strconv.Itoa(i)))
			}
		})
		wg.Go(func() {
			for range 100 {
				var b bytes.Buffer
				err := m.Save(&b, nil)
				if err == nil {
					err = m.Restore(bytes.NewReader(blob))
				}
				mu.Lock()
				blobs, errs = append(blobs, b.Bytes()), append(errs, err)
				mu.Unlock()
			}
		})
		wg.Wait()
		for i, b := range blobs {
			if errs[i] != nil {
				t.Fatalf("save or restore %d: %v", i, errs[i])
			}
			fresh, _, _ := restoreRig(t)
			if err := fresh.Restore(bytes.NewReader(b)); err != nil {
				t.Fatalf("save %d does not restore: %v", i, err)
			}
		}
		if msg := whole(m, powered()); msg != "" {
			t.Error(msg)
		}
	})
	t.Run("a restore racing Stop is either whole and published or refused as stopped", func(t *testing.T) {
		for range 100 {
			m, _, _ := restoreRig(t)
			calm := saved(t, build(t, rigOpts{clk: clock.NewDriven(epoch.Add(time.Second))}))
			seq := m.View().Seq()
			var err error
			var wg sync.WaitGroup
			wg.Go(func() { err = m.Restore(bytes.NewReader(calm)) })
			m.Stop()
			wg.Wait()
			b, _, _ := m.Events(seq)
			switch {
			case err == nil && len(b) == 1:
			case errors.Is(err, machine.ErrStopped) && len(b) == 0:
			default:
				t.Fatalf("Restore = %v with %d batches after it", err, len(b))
			}
			if err := m.Restore(bytes.NewReader(calm)); !errors.Is(err, machine.ErrStopped) {
				t.Fatalf("Restore after Stop = %v", err)
			}
		}
	})
}

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// A text may be written with escapes, a surrogate pair among them, and is read as the text it names; a surrogate
// half alone names none, which no save writes.
func TestSnapshotTextEscapes(t *testing.T) {
	_, _, blob := restoreRig(t)
	with := func(text string) []byte {
		planted := mutate(t, blob, func(v map[string]any) { entry(v, gpuActive)["text"] = "ZZZ" })
		return []byte(strings.Replace(string(planted), "ZZZ", text, 1))
	}
	m, _, _ := restoreRig(t)
	if err := m.Restore(bytes.NewReader(with(`a\u00e9\ud83d\ude00\u003c`))); err != nil {
		t.Fatalf("Restore of escaped text: %v", err)
	}
	if got, _ := m.View().Value(gpuActive); got.Text != "a\u00e9\U0001F600<" {
		t.Errorf("the text reads as %q", got.Text)
	}
	for _, text := range []string{`a\ud800b`, `\ude00`, `\ud83dx`} {
		m, _, _ := restoreRig(t)
		before, seq := saved(t, m), m.View().Seq()
		refused(t, m, m.Restore(bytes.NewReader(with(text))), before, seq, machine.ErrSnapshot)
	}
}
