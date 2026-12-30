// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
)

// snapshotBody is a node snapshot of one controller, bmc, with the members given raw.
func snapshotBody(store, reports, lockdown, accounts, next string) []byte {
	var ms []string
	for _, m := range []struct{ k, v string }{{"store", store}, {"reports", reports}, {"lockdown", lockdown},
		{"accounts", accounts}, {"nextAccount", next}} {
		if m.v != "" {
			ms = append(ms, `"`+m.k+`":`+m.v)
		}
	}
	return []byte(`{"format":1,"machine":{},"controllers":{"bmc":{` + strings.Join(ms, ",") + `}}}`)
}

func TestReadSnapshotForm(t *testing.T) {
	t.Parallel()
	lim := map[string]bounds{"bmc": {store: 2, reports: 2}}
	valueOf := func(n int) string { return `"` + strings.Repeat("v", n-2) + `"` }
	kept := func(v string) string { return `[{"path":"/p","pointer":"/a","value":` + v + `}]` }
	report := `{"id":"r","text":"1","validity":"valid","at":"2026-03-04T05:06:07Z"}`
	good := snapshotBody(kept(valueOf(4<<10)), "["+report+","+report+"]", `false`, oneAccount, `2`)
	got, err := readSnapshot(good, lim, nil)
	if d := got.controllers["bmc"]; err != nil || len(d.Accounts) != 1 || d.NextAccount != 2 ||
		len(d.Accounts[0].Digest) != 32 || len(d.Store[0].Value) != 4<<10 {
		t.Fatalf("a snapshot within every bound reads as %+v, %v", got.controllers, err)
	}
	edited := func(old, repl string) string { return strings.Replace(oneAccount, old, repl, 1) }
	accounts := func(n int) string {
		one := oneAccount[1 : len(oneAccount)-1]
		return "[" + strings.TrimSuffix(strings.Repeat(one+",", n), ",") + "]"
	}
	for name, b := range map[string][]byte{
		"no accounts":                 snapshotBody(`[]`, `[]`, `false`, ``, `2`),
		"a value past its bound":      snapshotBody(kept(valueOf(4<<10+1)), `[]`, `false`, oneAccount, `2`),
		"more accounts than a table":  snapshotBody(`[]`, `[]`, `false`, accounts(17), `2`),
		"a digest not hex":            snapshotBody(`[]`, `[]`, `false`, edited("00112233", "zz112233"), `2`),
		"a digest too short":          snapshotBody(`[]`, `[]`, `false`, edited("00112233", ""), `2`),
		"a lockdown that is a string": snapshotBody(`[]`, `[]`, `"false"`, oneAccount, `2`),
		"a member twice": []byte(strings.Replace(string(snapshotBody(`[]`, `[]`, `false`, oneAccount, `2`)),
			`"lockdown":false`, `"lockdown":false,"lockdown":false`, 1)),
		"a member in another case": []byte(strings.Replace(string(snapshotBody(`[]`, `[]`, `false`, oneAccount, `2`)),
			`"lockdown"`, `"Lockdown"`, 1)),
		"an unknown account member": snapshotBody(`[]`, `[]`, `false`, edited(`"id"`, `"pw":"x","id"`), `2`),
		"a report entry past its bound": snapshotBody(`[]`, "["+strings.Repeat(report+",", 2)+report+"]", `false`,
			oneAccount, `2`),
		"a store entry past its bound": snapshotBody(`[{"path":"/p","pointer":"/a","value":1},{"path":"/p","pointer":"/b",`+
			`"value":1},{"path":"/p","pointer":"/c","value":1}]`, `[]`, `false`, oneAccount, `2`),
	} {
		if got, err := readSnapshot(b, lim, nil); !errors.Is(err, errSnapshot) || got.machine != nil || got.controllers != nil {
			t.Errorf("%s: read as %v, %v", name, got.controllers, err)
		}
	}
}

// A hostile snapshot is refused, or handed on, in work and memory bounded well below its size.
func TestReadSnapshotHostile(t *testing.T) {
	const size = 8 << 20
	fill := func(head, unit, tail string) []byte {
		var b strings.Builder
		b.WriteString(head)
		for i := 0; b.Len() < size; i++ {
			fmt.Fprintf(&b, unit, i)
		}
		b.WriteString(tail)
		return []byte(b.String())
	}
	lim := map[string]bounds{"bmc": {store: 64, reports: 64}}
	for name, b := range map[string][]byte{
		"many controller ids": fill(`{"format":1,"machine":{},"controllers":{`, `"%x":{},`, `"z":{}}}`),
		"many keys in a value": fill(`{"format":1,"machine":{},"controllers":{"bmc":{"store":[{"path":"/p","pointer":"/a",`+
			`"value":{`, `"%x":1,`, `"z":1}}],"reports":[],"lockdown":false,"accounts":[],"nextAccount":1}}}`),
		"a long string": []byte(`{"format":1,"machine":{},"controllers":{"bmc":{"store":[{"path":"/p","pointer":"` +
			strings.Repeat("x", size) + `","value":1}],"reports":[],"lockdown":false,"accounts":[],"nextAccount":1}}}`),
	} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		_, err := readSnapshot(b, lim, nil)
		runtime.ReadMemStats(&after)
		if !errors.Is(err, errSnapshot) {
			t.Errorf("%s: read: %v", name, err)
		}
		if spent := after.TotalAlloc - before.TotalAlloc; spent > size/8 {
			t.Errorf("%s: reading %d bytes allocated %d", name, len(b), spent)
		}
	}
	keyed := fill(`{"format":1,"machine":{"state":{`, `"%x":1,`, `"z":1}},"controllers":{"bmc":{"store":[],"reports":[],`+
		`"lockdown":false,"accounts":[],"nextAccount":1}}}`)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	got, err := readSnapshot(keyed, lim, nil)
	runtime.ReadMemStats(&after)
	if err != nil || len(got.machine) < size/2 {
		t.Errorf("a machine part of many keys, for the machine to judge: %d bytes, %v", len(got.machine), err)
	}
	if spent := after.TotalAlloc - before.TotalAlloc; spent > size/8 {
		t.Errorf("handing on a machine part of %d bytes allocated %d", len(got.machine), spent)
	}
}

// Beside the machine's part, which the machine bounds, a snapshot holds at most what the operator's cap leaves.
func TestReadSnapshotDurableBytes(t *testing.T) {
	t.Parallel()
	lim := map[string]bounds{"bmc": {store: 2, reports: 2}}
	pad := strings.Repeat(" ", maxDurable)
	durable := `{"bmc":{"store":[],"reports":[],"lockdown":false,"accounts":[],"nextAccount":1}}`
	padded := []byte(`{"format":1,"machine":{` + pad + `},"controllers":` + durable + `}`)
	if _, err := readSnapshot(padded, lim, nil); err != nil {
		t.Errorf("a machine part of %d bytes: %v", len(pad), err)
	}
	bad := []byte(`{"format":1,"machine":{},"controllers":{` + pad + durable[1:] + `}`)
	if _, err := readSnapshot(bad, lim, nil); !errors.Is(err,
		errSnapshot) {
		t.Errorf("a controllers part of %d bytes: %v", len(pad)+len(durable), err)
	}
}

// A field is bounded as written, quotes included, and not as decoded.
func TestReadSnapshotFieldUnits(t *testing.T) {
	t.Parallel()
	lim := map[string]bounds{"bmc": {store: 2, reports: 2}}
	const field = 8 << 10
	kept := func(path string) []byte {
		return snapshotBody(`[{"path":`+path+`,"pointer":"/a","value":1}]`, `[]`, `false`, oneAccount, `2`)
	}
	held := func(validity string) []byte {
		return snapshotBody(`[]`, `[{"id":"r","text":"1","validity":`+validity+`,"at":"2026-03-04T05:06:07Z"}]`, `false`,
			oneAccount, `2`)
	}
	quoted := func(unit string, n int) string { return `"` + strings.Repeat(unit, n) + `"` }
	for name, b := range map[string][]byte{
		"a path of the bound as written":     kept(quoted("p", field-2)),
		"a path escaped to the bound":        kept(quoted(`\u003c`, (field-2)/6)),
		"a validity of the bound as written": held(quoted("v", 30)),
	} {
		if _, err := readSnapshot(b, lim, nil); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, b := range map[string][]byte{
		"a path one byte past the bound":     kept(quoted("p", field-1)),
		"a path escaped past the bound":      kept(quoted(`\u003c`, (field-2)/6+1)),
		"a validity one byte past the bound": held(quoted("v", 31)),
	} {
		if got, err := readSnapshot(b, lim, nil); !errors.Is(err, errSnapshot) || got.machine != nil || got.controllers != nil {
			t.Errorf("%s: read as %v, %v", name, got.controllers, err)
		}
	}
}

// What a snapshot holds is written back as it was read, byte for byte: text not escaped for HTML, a value as it
// came, an instant to the nanosecond and a digest as hex.
func TestSnapshotWrittenAsRead(t *testing.T) {
	t.Parallel()
	lim := map[string]bounds{"bmc": {store: 2, reports: 2, logs: 2}}
	const in = `{"format":1,"machine":{"format":3,"state":{"q<&>":{"text":"a<b>&c"}}},"controllers":{"bmc":{` +
		`"store":[{"path":"/p<x>","pointer":"/a&b","value":{"k":[1.50,"<>&",null]}}],` +
		`"reports":[{"id":"r&1","text":"<36>","validity":"valid","at":"2026-03-04T05:06:07.123456789Z"}],` +
		`"lockdown":true,"accounts":[{"id":"1","userName":"u<>&","roleId":"Administrator","configured":true,` +
		`"enabled":false,"digest":"` + digestHex + `","failures":3,"failed":"2026-03-04T05:06:07.5Z",` +
		`"lockedUntil":"2026-03-04T06:06:07Z"}],"nextAccount":9}}}`
	moved := strings.Replace(in, `"nextAccount":9}`, `"nextAccount":9,"moved":["q<&>","r"]}`, 1)
	const logs = `"logs":[{"name":"sel","captured":3,"next":7,"entries":[{"id":5,"entry":"a<&>",` +
		`"at":"2026-03-04T05:06:07.5Z"},{"id":6,"entry":"b","at":"2026-03-04T05:06:08Z"}]},` +
		`{"name":"other","captured":0,"next":1,"entries":[]}]`
	logged := strings.Replace(in, `"nextAccount":9}`, `"nextAccount":9,`+logs+`}`, 1)
	for _, in := range []string{in, moved, logged} {
		got, err := readSnapshot([]byte(in), lim, nil)
		if err != nil {
			t.Fatal(err)
		}
		if out := snapshotAgain(t, got.machine, got.controllers); string(out) != in {
			t.Errorf("written again as\n%s\nwant\n%s", out, in)
		}
	}
	for name, edit := range map[string][2]string{
		"a digest of 31 bytes":      {digestHex, digestHex[2:]},
		"a digest not hex":          {digestHex, "zz" + digestHex[2:]},
		"an instant past a month":   {"2026-03-04T05:06:07.5Z", "2026-13-04T05:06:07.5Z"},
		"moved twice":               {`"nextAccount":9}`, `"nextAccount":9,"moved":[],"moved":[]}`},
		"a moved key not a string":  {`"nextAccount":9}`, `"nextAccount":9,"moved":[1]}`},
		"moved not a list":          {`"nextAccount":9}`, `"nextAccount":9,"moved":"a"}`},
		"moved in a member's place": {`"lockdown":true,`, `"moved":[],`},
		"logs twice":                {`"nextAccount":9}`, `"nextAccount":9,"logs":[],"logs":[]}`},
		"log entries past the bound": {`"nextAccount":9}`, `"nextAccount":9,"logs":[{"name":"a","captured":0,"next":4,` +
			`"entries":[{"id":1,"entry":"e","at":"2026-03-04T05:06:07Z"},{"id":2,"entry":"e","at":"2026-03-04T05:06:07Z"}]},` +
			`{"name":"b","captured":0,"next":4,"entries":[{"id":3,"entry":"e","at":"2026-03-04T05:06:07Z"}]}]}`},
		"a log entry of no id": {`"nextAccount":9}`, `"nextAccount":9,"logs":[{"name":"a","captured":0,"next":2,` +
			`"entries":[{"entry":"e","at":"2026-03-04T05:06:07Z"}]}]}`},
		"a log of another member": {`"nextAccount":9}`, `"nextAccount":9,"logs":[{"name":"a","captured":0,"next":1,` +
			`"entries":[],"size":1}]}`},
		"logs not a list": {`"nextAccount":9}`, `"nextAccount":9,"logs":{}}`},
	} {
		bad := strings.Replace(in, edit[0], edit[1], 1)
		if _, err := readSnapshot([]byte(bad), lim, nil); !errors.Is(err, errSnapshot) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The envelope names the controllers there are, each once, beside the machine's part and the format, and ends there.
func TestReadSnapshotEnvelope(t *testing.T) {
	t.Parallel()
	lim := map[string]bounds{"bmc": {store: 2, reports: 2}, "satellite": {store: 2, reports: 2}}
	const bmc = `"bmc":{"store":[],"reports":[],"lockdown":false,"accounts":[],"nextAccount":1}`
	const satellite = `"satellite":{"store":[],"reports":[],"lockdown":false,"accounts":[],"nextAccount":0}`
	envelope := func(format, machine, controllers string) []byte {
		return []byte(`{"format":` + format + `,"machine":` + machine + `,"controllers":` + controllers + `}`)
	}
	good := envelope("1", `{"a": 1}`, `{`+bmc+`,`+satellite+`}`)
	if got, err := readSnapshot(good, lim, nil); err != nil || string(got.machine) != `{"a": 1}` || len(got.controllers) != 2 {
		t.Fatalf("a snapshot of every controller reads as %q, %v, %v", got.machine, got.controllers, err)
	}
	for name, b := range map[string][]byte{
		"a controller twice":        envelope("1", `{}`, `{`+bmc+`,`+satellite+`,`+bmc+`}`),
		"a controller missing":      envelope("1", `{}`, `{`+bmc+`}`),
		"a controller unknown":      envelope("1", `{}`, `{`+bmc+`,`+satellite+`,"dpu":{}}`),
		"a controller in its place": envelope("1", `{}`, `{`+bmc+`,`+strings.Replace(satellite, "satellite", "dpu", 1)+`}`),
		"controllers a list":        envelope("1", `{}`, `[]`),
		"a machine part a list":     envelope("1", `[]`, `{`+bmc+`,`+satellite+`}`),
		"a machine part a string":   envelope("1", `"{}"`, `{`+bmc+`,`+satellite+`}`),
		"another format":            envelope("2", `{}`, `{`+bmc+`,`+satellite+`}`),
		"a format a string":         envelope("\"1\"", `{}`, `{`+bmc+`,`+satellite+`}`),
		"a format a fraction":       envelope("1.0", `{}`, `{`+bmc+`,`+satellite+`}`),
		"another value after":       append(append([]byte{}, good...), `{}`...),
		"a stray byte after":        append(append([]byte{}, good...), 'x'),
	} {
		if got, err := readSnapshot(b, lim, nil); !errors.Is(err, errSnapshot) || got.machine != nil || got.controllers != nil {
			t.Errorf("%s: read as %q, %v, %v", name, got.machine, got.controllers, err)
		}
	}
	if _, err := readSnapshot(append(append([]byte{}, good...), " \n"...), lim, nil); err != nil {
		t.Errorf("space after the snapshot: %v", err)
	}
}

// A name or an instant is bounded as written, and a controller id of any length is refused without being held.
func TestReadSnapshotNameBounds(t *testing.T) {
	lim := map[string]bounds{"bmc": {store: 2, reports: 2}}
	const instant = "2026-03-04T05:06:07."
	at := func(raw int) []byte {
		stamp := instant + strings.Repeat("0", raw-3-len(instant)) + "Z"
		return snapshotBody(`[]`, `[{"id":"r","text":"1","validity":"valid","at":"`+stamp+`"}]`, `false`, oneAccount, `2`)
	}
	if _, err := readSnapshot(at(64), lim, nil); err != nil {
		t.Errorf("an instant of 64 bytes as written: %v", err)
	}
	if _, err := readSnapshot(at(65), lim, nil); !errors.Is(err, errSnapshot) {
		t.Errorf("an instant of 65 bytes as written: %v", err)
	}
	const size = 8 << 20
	body := []byte(`{"format":1,"machine":{},"controllers":{"` + strings.Repeat("i", size) + `":{}}}`)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, err := readSnapshot(body, lim, nil)
	runtime.ReadMemStats(&after)
	if !errors.Is(err, errSnapshot) {
		t.Errorf("a controller id of %d bytes: %v", size, err)
	}
	if spent := after.TotalAlloc - before.TotalAlloc; spent > size/8 {
		t.Errorf("a controller id of %d bytes allocated %d", size, spent)
	}
}

// A value restored into a store is its own, not a view of the snapshot it came in, which may be large and is let go.
func TestReadSnapshotValuesOwnTheirBytes(t *testing.T) {
	t.Parallel()
	b := snapshotBody(`[{"path":"/p","pointer":"/a","value":{"k":"held"}}]`, `[]`, `false`, oneAccount, `2`)
	held, err := readSnapshot(b, map[string]bounds{"bmc": {store: 2, reports: 2}}, nil)
	if err != nil || len(held.controllers["bmc"].Store) != 1 {
		t.Fatalf("read as %v, %v", held.controllers, err)
	}
	for i := range b {
		b[i] = '#'
	}
	if got := string(held.controllers["bmc"].Store[0].Value); got != `{"k":"held"}` {
		t.Errorf("after the snapshot's bytes changed the value reads %s", got)
	}
}

// The machine's part is bounded as written, before the machine reads it.
func TestReadSnapshotMachineBound(t *testing.T) {
	t.Parallel()
	const head, tail = `{"format":1,"machine":{"x":"`, `"},"controllers":{}}`
	part := len(`{"x":""}`)
	b := []byte(head + strings.Repeat("x", machine.MaxSnapshot+1-part) + tail)
	if got, err := readSnapshot(b, map[string]bounds{}, nil); !errors.Is(err, errSnapshot) || got.machine != nil {
		t.Errorf("a machine part a byte past the bound reads %d bytes, %v", len(got.machine), err)
	}
	b = append(b[:len(head)], b[len(head)+1:]...)
	if got, err := readSnapshot(b, map[string]bounds{}, nil); err != nil || len(got.machine) != machine.MaxSnapshot {
		t.Errorf("a machine part at the bound reads %d bytes, %v", len(got.machine), err)
	}
}

func TestACLossOutlivesLife(t *testing.T) {
	t.Run("a life that starts while the machine has no AC starts dark and boots when the AC comes back", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "relay"}, func(t *testing.T, m *machines.M) {
			clk := clock.NewDriven(epoch)
			n, err := storedAt(t, m).New(t, clk)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				_ = n.Serve(ctx)
			})
			pl := m.PlatformAt(t, m.Bundles(t)[0])
			feed := nodetest.OnlyKey(t, "power sources", pl.Hardware.Power.Sources)
			n.act(machine.Feed{Feed: feed})
			testkit.Must(t, n.relive())
			for id, sim := range n.life.controllers() {
				if !sim.Down() {
					t.Errorf("controller %s of a life started with no AC is up", id)
				}
			}
			n.act(machine.Feed{Feed: feed, On: true})
			clk.Advance(bootOf(t, m, answerer.BMC) - time.Nanosecond)
			if !n.life.ctl.Down() {
				t.Error("the BMC is up before its boot after the AC came back has ended")
			}
			clk.Advance(time.Nanosecond)
			if n.life.ctl.Down() {
				t.Error("the BMC is down once its boot after the AC came back has ended")
			}
		})
	})
}

// The desync member of a snapshot names only controllers that desync, or that the node holds aside, each once, and is
// the one member that may be left out.
func TestReadSnapshotDesync(t *testing.T) {
	t.Parallel()
	desyncs := map[string]bool{"bmc": true}
	read := func(rest string) error {
		_, err := readSnapshot([]byte(`{"format":1,"machine":{},"controllers":{}`+rest+`}`), map[string]bounds{},
			desyncs)
		return err
	}
	if err := read(`,"desync":{"bmc":` + heldState + `}`); err != nil {
		t.Errorf("a desync member of a controller that desyncs: %v", err)
	}
	if err := read(``); err != nil {
		t.Errorf("no desync member: %v", err)
	}
	for name, rest := range map[string]string{
		"a controller that does not desync": `,"desync":{"satellite":` + heldState + `}`,
		"a controller twice":                `,"desync":{"bmc":` + heldState + `,"bmc":` + heldState + `}`,
		"the member twice":                  `,"desync":{},"desync":{}`,
	} {
		if err := read(rest); !errors.Is(err, errSnapshot) {
			t.Errorf("%s: %v, want errSnapshot", name, err)
		}
	}
	aside := func(rest string) (map[string]*belief.State, error) {
		got, err := readSnapshot([]byte(`{"format":1,"machine":{},"controllers":{"satellite":{"store":[],"reports":[],`+
			`"lockdown":false,"accounts":[],"nextAccount":1}}`+rest+`}`),
			map[string]bounds{"satellite": {}}, map[string]bool{"bmc": true, "satellite": true})
		return got.desync, err
	}
	held, err := aside(`,"desync":{"satellite":` + heldState + `}`)
	testkit.Must(t, err)
	if again, err := held["satellite"].Encode(); err != nil || string(again) != heldState {
		t.Errorf("the desync of a controller held aside reads %s, %v; want it kept as written", again, err)
	}
	for name, rest := range map[string]string{
		"not a state": `,"desync":{"satellite":{"now":"never"}}`,
		"twice":       `,"desync":{"satellite":` + heldState + `,"satellite":` + heldState + `}`,
	} {
		if _, err := aside(rest); !errors.Is(err, errSnapshot) {
			t.Errorf("a controller held aside, its desync %s: %v, want errSnapshot", name, err)
		}
	}
	for _, missing := range []string{`{"machine":{},"controllers":{}}`, `{"format":1,"controllers":{}}`,
		`{"format":1,"machine":{}}`} {
		if _, err := readSnapshot([]byte(missing), map[string]bounds{}, desyncs); !errors.Is(err, errSnapshot) {
			t.Errorf("%s: %v, want errSnapshot", missing, err)
		}
	}
}
