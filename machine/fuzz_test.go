// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// FuzzRestore holds, for any bytes, that Restore either refuses with one of its errors and leaves the machine
// as it was, or restores a state that saves and restores again unchanged, and from which the machine runs on
// with its stream whole.
func FuzzRestore(f *testing.F) {
	_, _, blob := restoreRig(f)
	f.Add(blob)
	f.Add(appendTop(f, blob, `"State":{"`+gpuActive.String()+`":{"text":"`+canary+`","validity":"valid"}}`))
	f.Add(mutate(f, blob, func(v map[string]any) { entry(v, gpuActive)["Text"] = canary }))
	f.Add(mutate(f, blob, func(v map[string]any) { entry(v, gpuActive)["text"] = "" }))
	f.Add(mutate(f, blob, func(v map[string]any) { entry(v, gpuStaged)["text"] = "" }))
	f.Add(mutate(f, blob, func(v map[string]any) { v["lostFeeds"] = []any{"feed-a", 1} }))
	for _, h := range hostile(f, blob) {
		if len(h.data) < 4096 {
			f.Add(h.data)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		m, clk, _ := restoreRig(t)
		before, seq := saved(t, m), m.View().Seq()
		if err := m.Restore(bytes.NewReader(data)); err != nil {
			if !slices.ContainsFunc(sentinels, func(e error) bool { return errors.Is(err, e) }) {
				t.Fatalf("Restore refused with %v, wrapping none of its errors", err)
			}
			refused(t, m, err, before, seq, sentinels...)
			return
		}
		once := saved(t, m)
		if msg := same(data, once); msg != "" {
			t.Fatal(msg)
		}
		again, _, _ := restoreRig(t)
		if err := again.Restore(bytes.NewReader(once)); err != nil {
			t.Fatalf("a restored state does not restore once saved: %v", err)
		}
		if twice := saved(t, again); !bytes.Equal(twice, once) {
			t.Fatalf("saved, restored and saved again it changed:\n%s\n%s", once, twice)
		}
		if b := since(t, m, seq); len(b) > 1 {
			t.Fatalf("one restore published %d batches", len(b))
		}
		clk.Advance(time.Hour)
		for _, c := range []machine.Command{stageImage("gpu1", "f"), feedOff, feedOn, hostOn} {
			m.Do(c)
		}
		if msg := whole(m, powered()); msg != "" {
			t.Fatal(msg)
		}
		last, _, _ := restoreRig(t)
		if err := last.Restore(bytes.NewReader(saved(t, m))); err != nil {
			t.Fatalf("the state the machine ran on to does not restore: %v", err)
		}
	})
}

// same says how a snapshot restored and saved again differs from the snapshot read, "" when it holds the same
// state, seed and platform, and the same transitions with the same time left. The input is read here by a
// decoder of its own, member names exactly as written.
func same(input, out []byte) string {
	type doc struct {
		Platform  string
		Seed      json.Number
		Now       time.Time
		State     map[string]map[string]string
		Scheduled []map[string]string
	}
	var docs [2]doc
	for i, b := range [][]byte{input, out} {
		var v map[string]any
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		if err := d.Decode(&v); err != nil {
			return fmt.Sprintf("an accepted snapshot does not decode: %v", err)
		}
		x := &docs[i]
		x.Platform, _ = v["sku"].(string)
		x.Seed, _ = v["seed"].(json.Number)
		if s, ok := v["now"].(string); !ok || x.Now.UnmarshalText([]byte(s)) != nil {
			return "an accepted snapshot has no instant"
		}
		x.State = map[string]map[string]string{}
		state, _ := v["state"].(map[string]any)
		for k, e := range state {
			e, _ := e.(map[string]any)
			text, _ := e["text"].(string)
			validity, _ := e["validity"].(string)
			x.State[k] = map[string]string{"text": text, "validity": validity, "members": fmt.Sprint(len(e))}
		}
		sched, _ := v["scheduled"].([]any)
		for _, p := range sched {
			p, _ := p.(map[string]any)
			due, _ := p["due"].(string)
			var at time.Time
			if at.UnmarshalText([]byte(due)) != nil {
				return "an accepted transition has no due instant"
			}
			target, _ := p["target"].(string)
			event, _ := p["event"].(string)
			x.Scheduled = append(x.Scheduled, map[string]string{"left": at.Sub(x.Now).String(), "target": target,
				"event": event})
		}
		slices.SortFunc(x.Scheduled, func(a, b map[string]string) int { return strings.Compare(a["target"], b["target"]) })
		x.Now = time.Time{}
	}
	if !reflect.DeepEqual(docs[0], docs[1]) {
		return fmt.Sprintf("restored and saved, the snapshot changed:\n%+v\n%+v", docs[0], docs[1])
	}
	return ""
}

// FuzzRestoreHost holds the same for a machine whose host walks a POST and answers graceful requests, seeded
// part way through POST with a request in hand and the mailbox full.
func FuzzRestoreHost(f *testing.F) {
	o := rigOpts{state: standby(), hosts: failingHost(true)}
	seed := func(t testing.TB) (*machine.Core, *clock.Driven) {
		clk := clock.NewDriven(epoch)
		p := o
		p.clk = clk
		return build(t, p), clk
	}
	m, clk := seed(f)
	mustDo(f, m, bootReq("Pxe", "Boot0002", false), machine.Applied)
	mustDo(f, m, stageQuiet, machine.Applied)
	mustDo(f, m, hostOn, machine.Applied)
	mustDo(f, m, shutdown, machine.Applied)
	clk.Advance(3 * time.Second)
	blob := saved(f, m)
	f.Add(blob)
	f.Add(mutate(f, blob, func(v map[string]any) { entry(v, hostBoot)["text"] = complete }))
	held := build(f, o)
	if err := held.AttachBIOS("host", asker{make(chan uint64, 1)}); err != nil {
		f.Fatal(err)
	}
	mustDo(f, held, hostOn, machine.Applied)
	f.Add(saved(f, held))
	booted := build(f, rigOpts{hosts: none(machine.OSHonours)})
	mustDo(f, booted, shutdown, machine.Applied)
	f.Add(saved(f, booted))
	for _, faults := range [][]string{{statekey.FaultUnconsumed, statekey.FaultIgnoreOverride, statekey.FaultNoBoot},
		{statekey.FaultIgnoreOverride}, {statekey.FaultApplyFails}} {
		at := clock.NewDriven(epoch)
		faulted := build(f, rigOpts{state: standby(), hosts: failingHost(true), clk: at})
		for _, fault := range faults {
			arg := ""
			if fault == statekey.FaultApplyFails {
				arg = "A.1.Failed"
			}
			mustDo(f, faulted, cmd(operator, machine.Fault{Target: "host", Name: fault, Arg: arg}), machine.Applied)
		}
		mustDo(f, faulted, bootReq("Pxe", "", false), machine.Applied)
		mustDo(f, faulted, stageQuiet, machine.Applied)
		mustDo(f, faulted, hostOn, machine.Applied)
		f.Add(saved(f, faulted))
		at.Advance(time.Hour)
		f.Add(saved(f, faulted))
	}
	for _, os := range []machine.OS{{Computer: "host", Response: machine.OSDelays, Delay: 5 * time.Second},
		{Computer: "host", Response: machine.OSIgnores}} {
		set := build(f, rigOpts{hosts: none(machine.OSHonours)})
		mustDo(f, set, cmd(operator, os), machine.Applied)
		mustDo(f, set, shutdown, machine.Applied)
		f.Add(saved(f, set))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		m, clk := seed(t)
		before, seq := saved(t, m), m.View().Seq()
		if err := m.Restore(bytes.NewReader(data)); err != nil {
			refused(t, m, err, before, seq, sentinels...)
			return
		}
		once := saved(t, m)
		again, _ := seed(t)
		if err := again.Restore(bytes.NewReader(once)); err != nil {
			t.Fatalf("a restored state does not restore once saved: %v", err)
		}
		clk.Advance(time.Hour)
		for _, c := range []machine.Command{stageQuiet, shutdown, hostOff, hostOn, restart} {
			m.Do(c)
		}
		clk.Advance(time.Hour)
		last, _ := seed(t)
		if err := last.Restore(bytes.NewReader(saved(t, m))); err != nil {
			t.Fatalf("the state the machine ran on to does not restore: %v", err)
		}
	})
}

// FuzzRestoreTicking holds, for any bytes, that a machine with signals refuses them with one of its errors, or
// restores them, ticks on, and saves a state that restores again.
func FuzzRestoreTicking(f *testing.F) {
	m, clk := inputRig(f)
	clk.Advance(3 * time.Second)
	mustDo(f, m, gpuGone, machine.Applied)
	mustDo(f, m, cmd(operator, machine.SetSignal{Quantity: "psu1.out", Text: "12.5"}), machine.Applied)
	mustDo(f, m, cmd(operator, machine.Offset{Quantity: "gpu1.temp", By: "-0.25"}), machine.Applied)
	mustDo(f, m, gives("310.5"), machine.Applied)
	blob := saved(f, m)
	f.Add(blob)
	f.Add(mutate(f, blob, func(v map[string]any) { entry(v, gpuBias)["text"] = "999999999.999999" }))
	f.Add(mutate(f, blob, func(v map[string]any) { entry(v, gpuBias)["text"] = "1e3" }))
	f.Add(mutate(f, blob, func(v map[string]any) {
		entry(v, statekey.Held("psu1.out"))["text"] = "999999999.999999"
	}))
	f.Add(mutate(f, blob, func(v map[string]any) { entry(v, gpuLoadInput)["text"] = "999999999.999999" }))
	f.Add(mutate(f, blob, func(v map[string]any) { entry(v, gpuLoadInput)["text"] = "1e3" }))
	f.Add(mutate(f, blob, func(v map[string]any) { stateOf(v)["i:psu1.out"] = entry(v, gpuLoadInput) }))
	f.Add(mutate(f, blob, func(v map[string]any) { delete(stateOf(v), psuOut.String()) }))
	f.Add(mutate(f, blob, func(v map[string]any) { delete(stateOf(v), gpuAbsent.String()) }))
	f.Add(mutate(f, blob, func(v map[string]any) { entry(v, gpuTemp)["validity"] = "valid" }))
	f.Add(mutate(f, blob, func(v map[string]any) { entry(v, psuOut)["text"] = canary }))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, clk := inputRig(t)
		if err := m.Restore(bytes.NewReader(data)); err != nil {
			if !slices.ContainsFunc(sentinels, func(e error) bool { return errors.Is(err, e) }) {
				t.Fatalf("Restore refused with %v, wrapping none of its errors", err)
			}
			return
		}
		clk.Advance(7 * time.Second)
		m.Do(gpuBack)
		m.Do(hostOff)
		clk.Advance(2 * time.Second)
		again, _ := inputRigAt(t, clk.Now())
		if err := again.Restore(bytes.NewReader(saved(t, m))); err != nil {
			t.Fatalf("the state the machine ticked on to does not restore: %v", err)
		}
	})
}
