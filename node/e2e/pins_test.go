// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"

	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/machines"
)

const pinnedNumber = "250"

func TestPins(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-221", func(t *testing.T) {
		machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
			sys, counter, chassis := m.System(), m.Path("PortMetrics", 0), m.Chassis()
			state, count := m.Declared(t, sys, "/PowerState"), m.Declared(t, counter, "/TXBytes")
			r := pinnedOn(t, m, func(recs []answerer.Record) []answerer.Record {
				i := recordAt(t, recs, counter)
				recs[i].Body = replacedOnce(t, recs[i].Body, `("TXBytes":\s*)`+regexp.QuoteMeta(count)+`\b`, "${1}"+count+".0")
				return recs
			}, nil)
			s := r.store
			nat, rel := resourceAt(t, s, sys), resourceAt(t, s, counter)
			want := map[string][]byte{
				sys:     pinnedBody(t, nat.Body, "PowerState", state, pinnedState),
				counter: pinnedBody(t, rel.Body, "TXBytes", count+".0", pinnedNumber+".0"),
			}
			bmc, behind := string(answerer.BMC), string(m.RelayAnswerer(t))
			for _, p := range []string{pinJSON(bmc, sys, "/PowerState", "", "", pinnedState),
				pinJSON(behind, counter, "/TXBytes", "", "", pinnedNumber)} {
				if code := pinAt(t, r.n, "set", p); code != 204 {
					t.Fatalf("pin %s = %d, want 204", p, code)
				}
			}
			for _, p := range []string{sys, counter} {
				servedAs(t, r, "pinned GET "+p, r.fetch(t, "GET", p), resourceAt(t, s, p), want[p])
			}
			r.fetch(t, "GET", chassis)
			rows := requestsAt(t, r.n)
			if !lastRead(t, rows, sys).Pinned || !lastRead(t, rows, counter).Pinned || lastRead(t, rows, chassis).Pinned {
				t.Errorf("the log marks %+v, %+v and %+v; want the two pinned reads marked and no other",
					lastRead(t, rows, sys), lastRead(t, rows, counter), lastRead(t, rows, chassis))
			}
			at, _ := json.Marshal(epoch)
			if pins := pinsOf(t, statusBlock(t, r.n)["pins"]); len(pins) != 2 || `"`+pins[0].At+`"` != string(at) {
				t.Errorf("status lists %+v, want both pins with the time they were set", pins)
			}
			for _, p := range []string{pinJSON(bmc, sys, "/PowerState", "", "", ""),
				pinJSON(behind, counter, "/TXBytes", "", "", "")} {
				if code := pinAt(t, r.n, "clear", p); code != 204 {
					t.Fatalf("clear %s = %d, want 204", p, code)
				}
			}
			for _, p := range []string{sys, counter} {
				asCaptured(t, "GET "+p+" once cleared", r.fetch(t, "GET", p), resourceAt(t, s, p))
			}
			rows = requestsAt(t, r.n)
			if lastRead(t, rows, sys).Pinned || lastRead(t, rows, counter).Pinned {
				t.Errorf("reads after the pins were cleared are marked")
			}
		})
	})
	t.Run("T-REPLAY-105", func(t *testing.T) {
		machines.Each(t, nil, func(t *testing.T, m *machines.M) {
			r := pinnedOn(t, m, nil, nil)
			s, sys := r.store, m.System()
			name := m.Declared(t, sys, "/Name")
			if code := pinAt(t, r.n, "set", pinJSON(string(answerer.BMC), sys, "/Name", "", "", `"Pinned"`)); code != 204 {
				t.Fatalf("pin = %d, want 204", code)
			}
			nat := resourceAt(t, s, sys)
			servedAs(t, r, "GET "+sys, r.fetch(t, "GET", sys), nat, pinnedBody(t, nat.Body, "Name", name, `"Pinned"`))
			others := 0
			for _, res := range append(s.Resources(), s.Failures()...) {
				if res.Path == sys || strings.TrimSuffix(res.Path, "/") == sessionsAt {
					continue
				}
				others++
				asCaptured(t, "GET "+res.Path+" beside the pin", r.fetch(t, "GET", res.Path), res)
			}
			if others == 0 {
				t.Fatal("the capture holds no other resource")
			}
		})
	})
}

// reportEntry is one MetricValues entry, as the relayed controller writes it.
func reportEntry(id, property, value string) string {
	return `{"MetricId":"` + id + `","MetricProperty":"` + property + `","MetricValue":"` + value +
		`","Timestamp":"2026-01-01T00:00:00.000+00:00"}`
}

func reportBody(report string, entries ...string) []byte {
	return []byte(`{"@odata.id":"` + report + `","@odata.type":"#MetricReport.v1_5_2.MetricReport",` +
		`"Id":"` + path.Base(report) + `","MetricValues":[` + strings.Join(entries, ",") + `],"Name":"Report"}`)
}

func TestReportPins(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-222", func(t *testing.T) {
		machines.Each(t, []string{"relay", "metric-report"}, func(t *testing.T, m *machines.M) {
			report := m.Behind("MetricReport", 0)
			rx := m.Path("PortMetrics", 0) + "#/RXBytes"
			tx := m.Path("PortMetrics", 1) + "#/TXBytes"
			one, two, three := reportEntry("Receive", rx, "31"), reportEntry("TransmitAverage", tx, "250.5"),
				reportEntry("TransmitMax", tx, "300.0")
			oneAfter, threeAfter := reportEntry("Receive", rx, "40"), reportEntry("TransmitMax", tx, "310.0")
			for _, order := range []struct {
				name           string
				captured, want []byte
			}{
				{"second pass", reportBody(report, three, one, two), reportBody(report, threeAfter, oneAfter, two)},
			} {
				r := pinnedOn(t, m, func(recs []answerer.Record) []answerer.Record {
					recs[recordAt(t, recs, report)].Body = order.captured
					return recs
				}, nil)
				behind := string(m.RelayAnswerer(t))
				for _, p := range []string{pinJSON(behind, report, "", tx, "", "1"),
					pinJSON(behind, report, "/MetricValues/0/MetricValue", "", "", `"1"`),
					pinJSON(behind, report, "", rx, "TransmitMax", "1")} {
					if code := pinAt(t, r.n, "set", p); code != 400 {
						t.Errorf("%s: pin %s = %d, want 400: a tie left open, an entry by its place, an id not the entry's",
							order.name, p, code)
					}
				}
				for _, p := range []string{pinJSON(behind, report, "", rx, "", "40"),
					pinJSON(behind, report, "", tx, "TransmitMax", "310")} {
					if code := pinAt(t, r.n, "set", p); code != 204 {
						t.Fatalf("%s: pin %s = %d, want 204", order.name, p, code)
					}
				}
				servedAs(t, r, order.name+": GET the report", r.fetch(t, "GET", report), resourceAt(t, r.store, report),
					order.want)
			}
		})
	})
}

// fetchAs sends method on target with h and body, and returns the answer, from any goroutine; ctx ending ends it.
func fetchAs(ctx context.Context, c *wire.Client, method, target, body string, h ...wire.Header) (*wire.Response, error) {
	req := &wire.Request{Method: method, Target: target, Proto: "HTTP/1.1",
		Headers: append([]wire.Header{{Name: "Host", Value: "bmc"}}, h...)}
	if body != "" {
		req.Headers = append(req.Headers, wire.Header{Name: "Content-Type", Value: "application/json"},
			wire.Header{Name: "Content-Length", Value: strconv.Itoa(len(body))})
		req.Body = strings.NewReader(body)
	}
	var got []byte
	resp, _, err := c.Do(ctx, req, func(_ *wire.Response, b io.Reader) error {
		var err error
		got, err = io.ReadAll(b)
		return err
	})
	if err != nil {
		return nil, err
	}
	resp.Body = got
	return resp, nil
}

func TestPinnedWriteOrder(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-211", func(t *testing.T) {
		machines.Each(t, nil, pinnedWriteOrder)
	})
}

// cappedAt is table with the family's sessions held to n, so a create is refused once n are live.
func cappedAt(table profile.Table, family string, n int) profile.Table {
	table.Defaults = maps.Clone(table.Defaults)
	table.Images = maps.Clone(table.Images)
	set := func(p profile.Profile) profile.Profile {
		p.Sessions.Cap = manual(n)
		return p
	}
	table.Defaults[family] = set(table.Defaults[family])
	for k, p := range table.Images {
		if k.Family == family {
			table.Images[k] = set(p)
		}
	}
	return table
}

func pinnedWriteOrder(t *testing.T, m *machines.M) {
	sys := m.System()
	name, state := m.Declared(t, sys, "/Name"), m.Declared(t, sys, "/PowerState")
	const limit = 16
	capped := cappedAt(m.Families(t), m.Machine.Family, limit)
	settings := func(c *rig) { c.PinWrites, c.Seed, c.Profiles = true, []byte("serial-seed"), capped }
	r := pinnedOn(t, m, nil, settings)
	basic := r.credentials()
	login, _ := json.Marshal(map[string]string{"UserName": replayAccount.UserName, "Password": replayAccount.Password})
	const clients, rounds = 8, 12
	var (
		mu     sync.Mutex
		bodies = map[string]string{} // each PATCH's body, by the query that names it in the log
		wg     sync.WaitGroup
		done   = make(chan struct{})
		reads  sync.WaitGroup
	)
	addr := r.n.RedfishAddr().String()
	reader := wireClient(t, addr)
	conns := make([]*wire.Client, clients)
	for c := range conns {
		conns[c] = wireClient(t, addr)
	}
	// A test that ends early, a failsafe's Fatal among them, ends their requests by its context; the clients are
	// closed only once they are joined, and nothing reports after the test is over.
	t.Cleanup(func() {
		wg.Wait()
		reads.Wait()
	})
	// A request the test's end cut short is no failure of its own: the one that ended the test is reported.
	lost := func(format string, args ...any) {
		if t.Context().Err() == nil {
			t.Errorf(format, args...)
		}
	}
	reads.Go(func() {
		for range 200 {
			select {
			case <-done:
				return
			default:
			}
			got, err := fetchAs(t.Context(), reader, "GET", sys, "", basic...)
			if err != nil {
				lost("a read: %v", err)
				return
			}
			var v struct{ Name, PowerState any }
			err = json.Unmarshal(got.Body, &v)
			was, _ := json.Marshal(v.Name)
			now, _ := json.Marshal(v.PowerState)
			untouched := string(was) == name && string(now) == state
			if err != nil || !untouched && v.Name != v.PowerState {
				t.Errorf("a read saw Name %v and PowerState %v: one write half applied", v.Name, v.PowerState)
				return
			}
		}
	})
	for c, conn := range conns {
		wg.Go(func() {
			for i := range rounds {
				made, err := fetchAs(t.Context(), conn, "POST", sessionsAt, string(login), basic...)
				if err != nil {
					lost("client %d: %v", c, err)
					return
				}
				tag := fmt.Sprintf("w=c%d-r%d", c, i)
				body := fmt.Sprintf(`{"Name":"c%d-r%d","PowerState":"c%d-r%d"}`, c, i, c, i)
				mu.Lock()
				bodies[tag] = body
				mu.Unlock()
				if _, err := fetchAs(t.Context(), conn, "PATCH", sys+"?"+tag, body, basic...); err != nil {
					lost("client %d: %v", c, err)
					return
				}
				if loc, _ := value(made.Headers, "Location"); made.Status == 201 && i%3 != 2 {
					if _, err := fetchAs(t.Context(), conn, "DELETE", loc, "", basic...); err != nil {
						lost("client %d: %v", c, err)
						return
					}
				}
			}
		})
	}
	nodetest.Joined(t, &wg)
	close(done)
	nodetest.Joined(t, &reads)
	logged := requestsAt(t, r.n)
	var patched, refused int
	for _, row := range logged {
		switch {
		case row.Method == "PATCH" && row.Status/100 == 2:
			patched++
		case row.Method == "POST" && row.Status != 201:
			refused++
		}
	}
	if patched != clients*rounds || refused == 0 {
		t.Fatalf("%d PATCHes stored and %d creates refused, want all %d stored and some refused at the cap", patched,
			refused, clients*rounds)
	}

	serial := pinnedOn(t, m, nil, settings)
	for i, row := range logged {
		body := ""
		switch row.Method {
		case "POST":
			body = string(login)
		case "PATCH":
			body = bodies[row.Query]
		}
		target := row.Path
		if row.Query != "" {
			target += "?" + row.Query
		}
		got, err := fetchAs(t.Context(), serial.client, row.Method, target, body, basic...)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != row.Status {
			t.Fatalf("entry %d, %s %s: %d replayed serially, %d at once", i, row.Method, target, got.Status, row.Status)
		}
	}
	for _, p := range []string{sys, sessionsAt} {
		at, once := r.fetch(t, "GET", p), serial.fetch(t, "GET", p)
		if at.Status != 200 || !bytes.Equal(at.Body, once.Body) {
			t.Errorf("GET %s = %d %q at once, %d %q serially; want the same", p, at.Status, at.Body, once.Status,
				once.Body)
		}
	}
	// Reads take no turn among the writes, so only the writes' entries must match whole.
	writesOf := func(rows []requestRow) []requestRow {
		return slices.DeleteFunc(slices.Clone(rows), func(row requestRow) bool { return row.Method == "GET" })
	}
	if again := requestsAt(t, serial.n); !slices.Equal(writesOf(again[:len(logged)]), writesOf(logged)) {
		t.Errorf("the serial replay logs its writes otherwise than the log it replayed")
	}
}

func TestPinnedWriteShapes(t *testing.T) {
	t.Parallel()
	s := qryRaw(t)
	r := replayingOn(t, s, qryServed(t), func(c *rig) { c.PinWrites = true })
	t.Run("a PATCH's properties are pinned in the order the body gives them", func(t *testing.T) {
		got := r.fetch(t, "PATCH", qrySystem, `{"PowerState":"Off","AssetTag":"t","Name":"s","IndicatorLED":"Lit"}`)
		if got.Status != 204 {
			t.Fatalf("PATCH = %d", got.Status)
		}
		var pointers []string
		for _, p := range pinsOf(t, statusBlock(t, r.n)["pins"]) {
			pointers = append(pointers, p.Pointer)
		}
		if want := []string{"/PowerState", "/AssetTag", "/Name", "/IndicatorLED"}; !slices.Equal(
			pointers, want) {
			t.Errorf("pins %v, want %v", pointers, want)
		}
	})
	t.Run("a PATCH into an array's element, or of the session table, is refused and pins nothing", func(t *testing.T) {
		before := len(pinsOf(t, statusBlock(t, r.n)["pins"]))
		for _, w := range []struct{ path, body string }{
			{qrySystem, `{"Boot":{"BootOrder":{"1":"Boot0003"}}}`},
			{sessionsAt, `{"Name":"x"}`},
		} {
			if got := r.fetch(t, "PATCH", w.path, w.body); got.Status/100 == 2 {
				t.Errorf("PATCH %s %s = %d, want refused", w.path, w.body, got.Status)
			}
		}
		if code := pinAt(t, r.n, "set", pinJSON("bmc", sessionsAt, "/Members@odata.count", "", "", "5")); code != 400 {
			t.Errorf("an operator pin on the session table = %d, want 400", code)
		}
		if n := len(pinsOf(t, statusBlock(t, r.n)["pins"])); n != before {
			t.Errorf("%d pins after the refusals, want %d", n, before)
		}
		if got := r.fetch(t, "PATCH", qrySystem, `{"Boot":{"BootOrder":["Boot000B","Boot000A"]}}`); got.Status != 204 {
			t.Errorf("a PATCH of the whole array = %d, want 204", got.Status)
		}
	})
	t.Run("pin mode lists its write answer, which no capture gives, as a source", func(t *testing.T) {
		_, pinned := listedRows(t, r.n)["pinned write answer"]
		_, plain := listedRows(t, replayingOn(t, s, qryServed(t), nil).n)["pinned write answer"]
		if !pinned || plain {
			t.Errorf("the pinned write answer is listed %v in pin mode and %v without, want in pin mode alone", pinned,
				plain)
		}
	})
}

func TestPinnedReplayWrites(t *testing.T) {
	t.Parallel()
	t.Run("T-REPLAY-201", func(t *testing.T) {
		machines.Each(t, []string{"relay"}, func(t *testing.T, m *machines.M) {
			sys, board := m.System(), m.Relayed(0)
			state, boardState := m.Declared(t, sys, "/PowerState"), m.Declared(t, board, "/PowerState")
			table := m.Families(t)
			s := importedAs(t, m.Crawl(t, fixtures.CrawlDir), m.Machine.Family, table)
			rf, admins, _ := launchedNodes(t, rig{Capture: s, Profiles: table, Accounts: []controller.Account{replayAccount},
				PinWrites: true}, node.Replicas{Count: 1})
			addr, admin := rf[0], admins[0]
			r := replayingOn(t, s, table, nil)
			r.client = wireClient(t, addr)
			nat, rel := resourceAt(t, s, sys), resourceAt(t, s, board)
			for _, w := range []struct{ path, body string }{
				{sys, `{"PowerState":` + pinnedState + `}`},
				{board, `{"PowerState":"Off"}`},
			} {
				if got := r.fetch(t, "PATCH", w.path, w.body); got.Status/100 != 2 {
					t.Fatalf("PATCH %s = %d %q, want it stored as a pin", w.path, got.Status, got.Body)
				}
			}
			servedAs(t, r, "GET "+sys, r.fetch(t, "GET", sys), nat, pinnedBody(t, nat.Body, "PowerState", state, pinnedState))
			servedAs(t, r, "GET "+board, r.fetch(t, "GET", board), rel,
				pinnedBody(t, rel.Body, "PowerState", boardState, `"Off"`))
			pins := pinsOf(t, nodetest.StatusBlock(t, nodetest.TCPAdmin(admin))["pins"])
			if len(pins) != 2 || pins[0].Controller != string(answerer.BMC) || pins[0].Path != sys ||
				pins[0].Pointer != "/PowerState" || string(pins[0].Value) != pinnedState ||
				pins[1].Controller != string(m.RelayAnswerer(t)) || pins[1].Path != board || pins[1].Pointer != "/PowerState" ||
				string(pins[1].Value) != `"Off"` {
				t.Errorf("status lists %+v, want the two writes as pins", pins)
			}
			rows := requestsOf(t, []byte(adminRead(t, nodetest.TCPAdmin(admin), "/admin/v1/requests")))
			var marked []string
			for _, row := range rows {
				if row.Pinned {
					marked = append(marked, row.Method+" "+row.Path)
				}
			}
			if want := []string{"PATCH " + sys, "PATCH " + board, "GET " + sys, "GET " + board}; !slices.Equal(marked, want) {
				t.Errorf("the log marks %q, want %q", marked, want)
			}
		})
	})
	t.Run("in pin mode a write naming what the resource lacks, or without credentials, pins nothing", func(t *testing.T) {
		machines.Each(t, nil, func(t *testing.T, m *machines.M) {
			r := pinnedOn(t, m, nil, func(c *rig) { c.PinWrites = true })
			s, sys := r.store, m.System()
			if got := r.fetch(t, "PATCH", sys, `{"NoSuchProperty":1}`); got.Status != 405 {
				t.Errorf("PATCH of a property the resource lacks = %d, want the family's refusal", got.Status)
			}
			anon := &replay{store: s, client: wireClient(t, r.n.RedfishAddr().String())}
			if got := anon.fetch(t, "PATCH", sys, `{"Name":"Pinned"}`); got.Status != 401 {
				t.Errorf("PATCH without credentials = %d, want 401", got.Status)
			}
			if pins := pinsOf(t, statusBlock(t, r.n)["pins"]); len(pins) != 0 {
				t.Errorf("status lists %+v, want no pin", pins)
			}
			asCaptured(t, "GET "+sys, r.fetch(t, "GET", sys), resourceAt(t, s, sys))
			for _, row := range requestsAt(t, r.n) {
				if row.Pinned {
					t.Errorf("%s %s is marked, but no pin was set", row.Method, row.Path)
				}
			}
		})
	})
}

var adminRead = nodetest.AdminRead
