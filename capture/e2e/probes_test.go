// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/testing/stubbmc"
)

const (
	absent     = "/redfish/v1/TytoProbeAbsent"
	hosts      = "/redfish/v1/Hosts"
	host1      = hosts + "/1"
	enclosures = "/redfish/v1/Enclosures"
	firstETag  = `W/"r1"`

	expand1 = "?$expand=.($levels=1)"
	expand2 = "?$expand=.($levels=2)"
	expand3 = "?$expand=.($levels=3)"
)

// The root's first answer carries two ETags and each later answer another: only the first ETag of the
// first answer is the root's own.
func rootWithETags(body string) []stubbmc.Rule {
	tagged := func(ordinal int, etags ...string) stubbmc.Rule {
		headers := []wire.Header{{Name: "Content-Type", Value: "application/json"}}
		for _, e := range etags {
			headers = append(headers, wire.Header{Name: "ETag", Value: e})
		}
		headers = append(headers, wire.Header{Name: "Content-Length", Value: strconv.Itoa(len(body))})
		return answer("GET", "/redfish/v1/", ordinal, 200, headers, body)
	}
	return []stubbmc.Rule{tagged(1, firstETag, `"r2"`), tagged(0, `"later"`)}
}

func conditional(status int) stubbmc.Rule {
	r := answer("GET", "/redfish/v1/", 0, status, []wire.Header{{Name: "Content-Length", Value: "0"}}, "")
	r.Match.Headers = []wire.Header{{Name: "If-None-Match", Value: firstETag}}
	return r
}

// smallTree has a root with ETags naming its Systems and Chassis collections at paths of their own, one
// system, and no GPU, Sensors or collection of two members; rules given first answer before it.
func smallTree(t *testing.T, first ...stubbmc.Rule) *bmc {
	t.Helper()
	return serveTree(t, smallRules(first...)...)
}

func smallRules(first ...stubbmc.Rule) []stubbmc.Rule {
	root := `{"@odata.id":"/redfish/v1/","Systems":` + odata(hosts) + `,"Chassis":` + odata(enclosures) + `}`
	return slices.Concat(first, rootWithETags(root), []stubbmc.Rule{
		at(hosts, listing(hosts, host1)), at(host1, `{"@odata.id":"`+host1+`","Name":"Host 1","PowerState":"On"}`),
		at(enclosures, listing(enclosures)),
	})
}

// smallRun is the requests of a session run on smallTree up to the probes, and after them.
func smallRun() (before, after []stubbmc.Req) {
	before = []stubbmc.Req{get("/redfish/v1/"), post(coll), get(coll), get(hosts), get(host1)}
	for _, p := range append(slices.Clone(seedPaths), hosts, enclosures, host1) {
		before = append(before, get(p))
	}
	return before, []stubbmc.Req{get(host1), get(coll), remove(session1)}
}

// smallSent is what smallTree's probes send, in order: the catalogue's last seven.
var smallSent = []stubbmc.Req{get(hosts + "?only"), get(absent), get(enclosures + "/TytoProbeAbsent"), get(hosts),
	get(hosts), get("/redfish/v1/"), get("/redfish/v1/")}

// smallLines are smallTree's probes.jsonl lines when the probes are the requests from seq first on.
func smallLines(first int) []capdir.Probe {
	return slices.Concat([]capdir.Probe{sentAs("only", hosts, first), sentAs("unknown-path", absent, first+1),
		sentAs("unknown-chassis", enclosures+"/TytoProbeAbsent", first+2), sentAs("no-credentials", hosts, first+3),
		sentAs("invalid-token", hosts, first+4), sentAs("root-no-credentials", "/redfish/v1/", first+5),
		sentAs("root-if-none-match", "/redfish/v1/", first+6)}, notApplicable("select-id", "top-skip",
		"sensors-expand-1", "ports-expand-2", "processor-expand-3"))
}

// gpuLines are gpuTree's probes.jsonl lines, every probe sent from seq first on, with the GPU's Ports, the
// GPU and One given.
func gpuLines(first int, ports, gpu, one string) []capdir.Probe {
	return []capdir.Probe{sentAs("select-id", "/redfish/v1/Systems", first),
		sentAs("top-skip", "/redfish/v1/Systems", first+1), sentAs("only", one, first+2),
		sentAs("unknown-path", absent, first+3), sentAs("unknown-chassis", chassis+"/TytoProbeAbsent", first+4),
		sentAs("no-credentials", "/redfish/v1/Systems", first+5), sentAs("invalid-token", "/redfish/v1/Systems", first+6),
		sentAs("root-no-credentials", "/redfish/v1/", first+7), sentAs("root-if-none-match", "/redfish/v1/", first+8),
		sentAs("sensors-expand-1", c1Sensors, first+9), sentAs("ports-expand-2", ports, first+10),
		sentAs("processor-expand-3", gpu, first+11)}
}

func sentAs(id capdir.ProbeID, path string, seq int) capdir.Probe {
	return capdir.Probe{ID: id, Target: path, Outcome: "sent", Seq: &seq}
}

func unsent(ids ...capdir.ProbeID) []capdir.Probe {
	var out []capdir.Probe
	for _, id := range ids {
		out = append(out, capdir.Probe{ID: id, Outcome: "unsent"})
	}
	return out
}

func notApplicable(ids ...capdir.ProbeID) []capdir.Probe {
	var out []capdir.Probe
	for _, id := range ids {
		out = append(out, capdir.Probe{ID: id, Outcome: "not-applicable"})
	}
	return out
}

// wantOrder is the order probes.jsonl lists the catalogue in, the three $expand forms last.
var wantOrder = []capdir.ProbeID{"select-id", "top-skip", "only", "unknown-path", "unknown-chassis", "no-credentials",
	"invalid-token", "root-no-credentials", "root-if-none-match", "sensors-expand-1", "ports-expand-2",
	"processor-expand-3"}

// wantProbeLines holds when probes.jsonl is exactly want, put in wantOrder.
func wantProbeLines(t *testing.T, d *capdir.Dir, want ...capdir.Probe) {
	t.Helper()
	want = slices.Clone(want)
	slices.SortStableFunc(want, func(a, b capdir.Probe) int {
		return slices.Index(wantOrder, a.ID) - slices.Index(wantOrder, b.ID)
	})
	if got, w := asJSON(t, d.Probes), asJSON(t, want); got != w {
		t.Errorf("probes.jsonl holds\n%s\nwant\n%s", got, w)
	}
}

// lineOf is probes.jsonl's line for id, or one with no outcome.
func lineOf(d *capdir.Dir, id capdir.ProbeID) capdir.Probe {
	if i := slices.IndexFunc(d.Probes, func(p capdir.Probe) bool { return p.ID == id }); i >= 0 {
		return d.Probes[i]
	}
	return capdir.Probe{ID: id}
}

// probePhaseIs holds when the probe phase's lines are exactly the requests numbered from first on, in
// order, with no from, and are sent as wanted.
func probePhaseIs(t *testing.T, d *capdir.Dir, first int, want []stubbmc.Req) {
	t.Helper()
	var got []stubbmc.Req
	for _, l := range d.Requests {
		if l.Phase != "probe" {
			continue
		}
		if l.Seq != first+len(got) || l.From != "" {
			t.Errorf("probe line %d has from %q; want it numbered %d, with no from", l.Seq, l.From, first+len(got))
		}
		got = append(got, stubbmc.Req{Method: l.Method, Target: l.URL})
	}
	if !slices.Equal(got, want) {
		t.Errorf("the probe phase's lines are %v, want %v", got, want)
	}
}

// probesOf is the directory of a whole run with the probes on against b, which must end clean.
func probesOf(t *testing.T, b *bmc) *capdir.Dir {
	t.Helper()
	r, _ := newRun(t, b)
	r.Probes = true
	clean(t, complete(t, r))
	return readOut(t, r.Out)
}

func probesRecorded(t *testing.T, d *capdir.Dir, enabled bool) {
	t.Helper()
	if p := d.Capture.Probes; p != (capdir.Probes{Catalogue: 1, Enabled: enabled}) {
		t.Errorf("capture.json probes %+v, want catalogue 1, enabled %v", p, enabled)
	}
}

const (
	sys10        = "/redfish/v1/Systems/10"
	sys1         = "/redfish/v1/Systems/1"
	procs10      = sys10 + "/Processors"
	procs1       = sys1 + "/Processors"
	gpuA         = procs10 + "/GPU_A"
	cpuX         = procs1 + "/CPU_X"
	gpu1         = procs1 + "/ACC_1"
	gpu2         = procs1 + "/ACC_2"
	chassis      = "/redfish/v1/Chassis"
	c1           = chassis + "/C1"
	relayChassis = chassis + "/RELAY_ACC_1"
	linkPorts    = relayChassis + "/LinkPorts"
	fan0         = c1 + "/Sensors/Fan0"
	c1Sensors    = c1 + "/Sensors"
	relaySensors = relayChassis + "/Sensors"
)

func processor(kind, ports string) string {
	body := `{"@odata.type":"#Processor.v1_24_0.Processor","ProcessorType":"` + kind + `"`
	if ports != "" {
		body += `,"Ports":` + odata(ports)
	}
	return body + "}"
}

func systemBody(id, name string, more ...string) string {
	return `{"@odata.id":"` + id + `","Name":"` + name + `","PowerState":"On","Processors":` + odata(id+"/Processors") +
		`,"Sensors":` + odata(id+"/Sensors") + strings.Join(more, "") + `}`
}

// gpuTree is two systems: the relay's, named hostName to the start host-state read and crawlName to the
// crawl, with a lower-case gpu and two GPUs after a collection that names a GPU type; and another before
// it, at a path the relay's is a prefix of, whose name holds relay_ and RELAY0, with one GPU and, to the host
// read alone, one member. Before the crawl reaches them, a seed answered 404 with a GPU of two members
// and a seed of no members typed as an Oem processor. Then a sensor read before the first Sensors
// collection, Sensors look-alikes before both, and the root's own nested Members.
func gpuTree(t *testing.T, hostName, crawlName string, first ...stubbmc.Rule) *bmc {
	t.Helper()
	return serveTree(t, gpuRules(hostName, crawlName, first...)...)
}

// gpuRules are gpuTree's rules, for a BMC served some other way.
func gpuRules(hostName, crawlName string, first ...stubbmc.Rule) []stubbmc.Rule {
	root := `{"@odata.id":"/redfish/v1/","Systems":` + odata("/redfish/v1/Systems") + `,"Chassis":` + odata(chassis) +
		`,"Oem":{"Two":{"Members":[{},{}]},"One":{"Members":[{}]}}}`
	stray := `{"@odata.type":"#Processor.v1_24_0.Processor","ProcessorType":"GPU","Ports":` + odata(odataPath+"/Ports") +
		`,"Members":[{},{}]}`
	sensors := func(members ...string) string {
		return `{"@odata.type":"#SensorCollection.SensorCollection","Members":[` + strings.Join(odatas(members), ",") + `]}`
	}
	return slices.Concat(first, rootWithETags(root), []stubbmc.Rule{
		answer("GET", odataPath, 0, 404, []wire.Header{{Name: "Content-Type", Value: "application/json"},
			{Name: "Content-Length", Value: strconv.Itoa(len(stray))}}, stray),
		at("/redfish/v1/JsonSchemas", `{"@odata.type":"#OemProcessor.v1_0_0.OemProcessor","ProcessorType":"GPU",`+
			`"Members":[]}`),
		at("/redfish/v1/Systems", listing("/redfish/v1/Systems", sys10, sys1)),
		at(chassis, listing(chassis, c1, relayChassis)),
		nth(at(sys10, systemBody(sys10, "relay_tray RELAY0", `,"Members":[{}]`)), 1),
		at(sys10, systemBody(sys10, "relay_tray RELAY0")),
		nth(at(sys1, systemBody(sys1, hostName)), 1), at(sys1, systemBody(sys1, crawlName)),
		at(c1, `{"Fan":`+odata(fan0)+`,"Sensors":`+odata(c1Sensors)+`}`),
		at(relayChassis, `{"Sensors":`+odata(relaySensors)+`}`),
		at(procs10, listing(procs10, gpuA)),
		at(sys10+"/Sensors", `{"@odata.type":"#SensorCollectionV2.v1_0_0.SensorCollectionV2"}`),
		at(procs1, `{"@odata.type":"#ProcessorCollection.ProcessorCollection","ProcessorType":"GPU","Members":[`+
			strings.Join(odatas([]string{cpuX, gpu1, gpu2}), ",")+`]}`),
		at(sys1+"/Sensors", `{"@odata.type":"#OemSensorCollection.v1_0_0.OemSensorCollection"}`),
		at(fan0, `{"@odata.type":"#Sensor.v1_7_0.Sensor"}`),
		at(c1Sensors, sensors(fan0, c1+"/Sensors/Fan1")),
		at(relaySensors, sensors(relaySensors+"/T0")),
		at(gpuA, processor("GPU", gpuA+"/Ports")), at(cpuX, processor("gpu", cpuX+"/Ports")),
		at(gpu1, processor("GPU", linkPorts)), at(gpu2, processor("GPU", gpu2+"/Ports")),
		at(c1+"/Sensors/Fan1", "{}"), at(relaySensors+"/T0", "{}"),
		at(gpuA+"/Ports", listing(gpuA+"/Ports")), at(cpuX+"/Ports", listing(cpuX+"/Ports")),
		at(linkPorts, listing(linkPorts)), at(gpu2+"/Ports", listing(gpu2+"/Ports")),
	})
}

func odatas(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = odata(id)
	}
	return out
}

// gpuCrawl is gpuTree's crawl, breadth first.
var gpuCrawl = []string{"/redfish/v1/Systems", chassis, sys10, sys1, c1, relayChassis, procs10, sys10 + "/Sensors", procs1,
	sys1 + "/Sensors", fan0, c1Sensors, relaySensors, gpuA, cpuX, gpu1, gpu2, c1 + "/Sensors/Fan1", relaySensors + "/T0",
	gpuA + "/Ports", cpuX + "/Ports", linkPorts, gpu2 + "/Ports"}

func TestProbesSent(t *testing.T) {
	t.Run("T-CAP-050", func(t *testing.T) {
		t.Run("after a complete crawl and before the end host state, each once, in order, giving no links",
			func(t *testing.T) {
				probed := linkPorts + "/Probed"
				b := gpuTree(t, "Baseboard RELAY_0", "Baseboard 0", atQuery(linkPorts, expand2[1:], listing(linkPorts, probed)))
				d := probesOf(t, b)
				before := []stubbmc.Req{get("/redfish/v1/"), post(coll), get(coll), get("/redfish/v1/Systems"), get(sys10),
					get(sys1)}
				for _, p := range append(slices.Clone(seedPaths), gpuCrawl...) {
					before = append(before, get(p))
				}
				sent := []stubbmc.Req{get("/redfish/v1/Systems?$select=Id"), get("/redfish/v1/Systems?$top=1&$skip=1"),
					get(procs10 + "?only"), get(absent), get(chassis + "/TytoProbeAbsent"), get("/redfish/v1/Systems"),
					get("/redfish/v1/Systems"), get("/redfish/v1/"), get("/redfish/v1/"), get(c1Sensors + expand1),
					get(linkPorts + expand2), get(gpu1 + expand3)}
				onlyRequests(t, b, slices.Concat(before, sent, []stubbmc.Req{get(sys10), get(sys1), get(coll),
					remove(session1)})...)
				first := len(before) + 1
				probePhaseIs(t, d, first, sent)
				wantProbeLines(t, d, gpuLines(first, linkPorts, gpu1, procs10)...)
				probesRecorded(t, d, true)
				for _, i := range []int{first - 1, first, first + 1, first + 8, first + 9, first + 10} {
					e := b.Log()[i]
					if got, _ := header(e, "X-Auth-Token"); got != "stub-session-token-1" || d.Requests[i].Status != 200 {
						t.Errorf("%s carried the token %q and got %d; want the session's, and a 200", e.Target, got,
							d.Requests[i].Status)
					}
				}
				for _, l := range d.Links {
					if strings.Contains(l.From, "?") || l.Raw == probed {
						t.Errorf("links.jsonl holds %+v, from a probe's body", l)
					}
				}
			})

		t.Run("the relay is the one the start host state named RELAY_, and the first GPU is taken without one",
			func(t *testing.T) {
				b := gpuTree(t, "Baseboard 0", "Baseboard RELAY_0",
					at(registries, listing(registries, registries+"/Base")))
				d := probesOf(t, b)
				first := slices.IndexFunc(d.Requests, func(l capdir.Request) bool { return l.Phase == "probe" }) + 1
				if first != len(seedPaths)+len(gpuCrawl)+8 {
					t.Fatalf("the first probe is request %d, want %d", first, len(seedPaths)+len(gpuCrawl)+8)
				}
				wantProbeLines(t, d, gpuLines(first, gpuA+"/Ports", gpuA, registries)...)
			})

		t.Run("Ports from the first GPU that links them, the relay's preferred, the GPU itself the first", func(t *testing.T) {
			for _, c := range []struct {
				name, ports string
				bare        []string
			}{
				{"the relay's first GPU links none", gpu2 + "/Ports", []string{gpu1}},
				{"no GPU links them", "", []string{gpuA, gpu1, gpu2}},
			} {
				t.Run(c.name, func(t *testing.T) {
					var bare []stubbmc.Rule
					for _, g := range c.bare {
						bare = append(bare, at(g, processor("GPU", "")))
					}
					b := gpuTree(t, "Baseboard RELAY_0", "Baseboard 0", bare...)
					d := probesOf(t, b)
					want := notApplicable("ports-expand-2")
					if c.ports != "" {
						want = []capdir.Probe{sentAs("ports-expand-2", c.ports, lineFor(t, d, "GET", c.ports+expand2).Seq)}
					}
					want = append(want, sentAs("processor-expand-3", gpu1, lineFor(t, d, "GET", gpu1+expand3).Seq))
					if got := []capdir.Probe{lineOf(d, "ports-expand-2"), lineOf(d, "processor-expand-3")}; asJSON(t, got) !=
						asJSON(t, want) {
						t.Errorf("probes.jsonl holds %s, want %s", asJSON(t, got), asJSON(t, want))
					}
				})
			}
		})

		t.Run("none after a stop in the crawl", func(t *testing.T) {
			b := smallTree(t)
			r, _ := newRun(t, b)
			r.Probes = true
			before, _ := smallRun()
			r.Limits.MaxRequests = len(before) - 1
			ended(t, complete(t, r), r.Out.Path, 10, "max-requests")
			onlyRequests(t, b, append(before[:len(before)-1:len(before)-1], remove(session1))...)
			d := readOut(t, r.Out)
			wantProbeLines(t, d)
			probesRecorded(t, d, true)
		})

		t.Run("counted toward --max-requests, a stop leaving the rest unsent, applicable or not", func(t *testing.T) {
			before, _ := smallRun()
			first := len(before) + 1
			untagged := `{"@odata.id":"/redfish/v1/","Systems":` + odata(hosts) + `,"Chassis":` + odata(enclosures) + `}`
			for _, c := range []struct {
				name  string
				first []stubbmc.Rule
				n     int
				want  []capdir.Probe
			}{
				{"the last not applicable", []stubbmc.Rule{at("/redfish/v1/", untagged)}, 2, slices.Concat(smallLines(first)[:2],
					unsent("unknown-chassis", "no-credentials", "invalid-token", "root-no-credentials", "root-if-none-match",
						"sensors-expand-1", "ports-expand-2", "processor-expand-3"), notApplicable("select-id", "top-skip"))},
				{"the last held back", nil, 6, slices.Concat(smallLines(first)[:6], notApplicable("select-id", "top-skip"),
					unsent("root-if-none-match", "sensors-expand-1", "ports-expand-2", "processor-expand-3"))},
			} {
				t.Run(c.name, func(t *testing.T) {
					b := smallTree(t, c.first...)
					r, _ := newRun(t, b)
					r.Probes = true
					r.Limits.MaxRequests = len(before) + c.n
					ended(t, complete(t, r), r.Out.Path, 10, "max-requests")
					onlyRequests(t, b, slices.Concat(before, smallSent[:c.n], []stubbmc.Req{remove(session1)})...)
					wantProbeLines(t, readOut(t, r.Out), c.want...)
				})
			}
		})

		t.Run("a stop in a failed probe's checks leaves it sent and the rest unsent", inBubble(func(t *testing.T) {
			b := smallTree(t, busy(absent, 0), busyWith("/redfish/v1/", 2, 500))
			r, _ := newRun(t, b)
			r.Probes, r.Limits.HealthFails = true, 1
			ended(t, driven(t, r, b), r.Out.Path, 10, "unhealthy")
			before, _ := smallRun()
			onlyRequests(t, b, slices.Concat(before, smallSent[:2], []stubbmc.Req{rootAgain, remove(session1)})...)
			wantProbeLines(t, readOut(t, r.Out), slices.Concat(smallLines(len(before) + 1)[:2], notApplicable("select-id",
				"top-skip"), unsent("unknown-chassis", "no-credentials", "invalid-token", "root-no-credentials",
				"root-if-none-match", "sensors-expand-1", "ports-expand-2", "processor-expand-3"))...)
		}))

		t.Run("a probe's time paces the send after it, as a crawl request's does", inBubble(func(t *testing.T) {
			empty := []wire.Header{{Name: "Content-Length", Value: "0"}}
			for _, path := range []string{absent, enclosures} {
				b := smallTree(t, delayed(answer("GET", path, 0, 404, empty, ""), time.Second))
				r, _ := newRun(t, b)
				r.Probes, r.Limits.LatencyFactor = true, 1
				clean(t, driven(t, r, b))
				log := b.Log()
				i := slices.IndexFunc(log, func(e stubbmc.Entry) bool { return e.Target == path })
				if i < 0 || i+1 == len(log) {
					t.Fatalf("no request after %s: %+v", path, log)
				}
				if got := log[i+1].Arrived.Sub(log[i].Arrived); got != 2*time.Second {
					t.Errorf("%s %s was sent %v after %s, want 2s: its time after its end", log[i+1].Method, log[i+1].Target,
						got, path)
				}
				guardsAre(t, readOut(t, r.Out), capdir.Guards{Latency: 1})
			}
		}))

		t.Run("paced as any request", inBubble(func(t *testing.T) {
			const interval = 5 * time.Second
			b := smallTree(t)
			r, _ := newRun(t, b)
			r.Probes, r.Limits.Interval = true, interval
			clean(t, driven(t, r, b))
			before, after := smallRun()
			onlyRequests(t, b, slices.Concat(before, smallSent, after)...)
			gapsAre(t, "gaps between requests", gaps(b.Log()), repeated(interval, len(b.Log())-1)...)
		}))
	})

	t.Run("T-CAP-051", func(t *testing.T) {
		t.Run("no GPU, Sensors, Chassis, collection of two or root ETag", noGPU)
		t.Run("targets held to the crawl's rules, read with case", targetRules)
		t.Run("a root naming no Systems or Chassis collection", func(t *testing.T) {
			b := serveTree(t, at("/redfish/v1/", `{"@odata.id":"/redfish/v1/"}`))
			d := probesOf(t, b)
			before := []stubbmc.Req{get("/redfish/v1/"), post(coll), get(coll), get("/redfish/v1/Systems")}
			for _, p := range seedPaths {
				before = append(before, get(p))
			}
			onlyRequests(t, b, slices.Concat(before, []stubbmc.Req{get(absent), get("/redfish/v1/"), get(coll),
				remove(session1)})...)
			first := len(before) + 1
			wantProbeLines(t, d, slices.Concat(notApplicable("ports-expand-2", "processor-expand-3",
				"sensors-expand-1", "select-id", "top-skip", "only"), []capdir.Probe{sentAs("unknown-path", absent, first)},
				notApplicable("unknown-chassis", "no-credentials", "invalid-token"),
				[]capdir.Probe{sentAs("root-no-credentials", "/redfish/v1/", first+1)}, notApplicable("root-if-none-match"))...)
		})
	})
}

// noGPU runs on a tree whose one system has a CPU alone, and whose root names no Chassis and has no ETag.
func noGPU(t *testing.T) {
	const only = "/redfish/v1/Systems/S1"
	root := `{"@odata.id":"/redfish/v1/","Systems":` + odata("/redfish/v1/Systems") + `}`
	b := serveTree(t, at("/redfish/v1/", root), at("/redfish/v1/Systems", listing("/redfish/v1/Systems", only)),
		at(only, systemBody(only, "RELAY_Baseboard_0")),
		at(only+"/Processors", listing(only+"/Processors", only+"/Processors/C0")),
		at(only+"/Processors/C0", processor("CPU", only+"/Processors/C0/Ports")))
	d := probesOf(t, b)
	before := []stubbmc.Req{get("/redfish/v1/"), post(coll), get(coll), get("/redfish/v1/Systems"), get(only)}
	for _, p := range append(slices.Clone(seedPaths), "/redfish/v1/Systems", only, only+"/Processors", only+"/Sensors",
		only+"/Processors/C0", only+"/Processors/C0/Ports") {
		before = append(before, get(p))
	}
	onlyRequests(t, b, slices.Concat(before, []stubbmc.Req{get("/redfish/v1/Systems?only"), get(absent),
		get("/redfish/v1/Systems"), get("/redfish/v1/Systems"), get("/redfish/v1/")},
		[]stubbmc.Req{get(only), get(coll), remove(session1)})...)
	first := len(before) + 1
	wantProbeLines(t, d, slices.Concat(
		notApplicable("ports-expand-2", "processor-expand-3", "sensors-expand-1", "select-id", "top-skip"),
		[]capdir.Probe{sentAs("only", "/redfish/v1/Systems", first), sentAs("unknown-path", absent, first+1)},
		notApplicable("unknown-chassis"),
		[]capdir.Probe{sentAs("no-credentials", "/redfish/v1/Systems", first+2),
			sentAs("invalid-token", "/redfish/v1/Systems", first+3), sentAs("root-no-credentials", "/redfish/v1/", first+4)},
		notApplicable("root-if-none-match"))...)
}

// relayedAt answers path as a controller behind the BMC does: a short ETag and Allow twice.
func relayedAt(path, query, body string) stubbmc.Rule {
	r := answer("GET", path, 0, 200, []wire.Header{{Name: "Content-Type", Value: "application/json"},
		{Name: "Content-Length", Value: strconv.Itoa(len(body))}, {Name: "ETag", Value: `"9c1e2f0a"`},
		{Name: "Pragma", Value: "no-cache"}, {Name: "Allow", Value: "GET, PATCH"}, {Name: "Allow", Value: "GET, PATCH"},
		{Name: "Cache-Control", Value: "private"}}, body)
	r.Match.Query = query
	return r
}

const (
	relaySystem = "/redfish/v1/Systems/RELAY_Baseboard_0"
	relayGPU    = relaySystem + "/Processors/ACC_1"
	relayPorts  = relayGPU + "/Ports"
)

// relayTree reaches the relay's GPU only through the relay's chassis.
func relayTree(t *testing.T, first ...stubbmc.Rule) *bmc {
	t.Helper()
	root := `{"@odata.id":"/redfish/v1/","Systems":` + odata("/redfish/v1/Systems") + `,"Chassis":` + odata(chassis) + `}`
	return serveTree(t, slices.Concat(first, []stubbmc.Rule{at("/redfish/v1/", root),
		at("/redfish/v1/Systems", listing("/redfish/v1/Systems", relaySystem)),
		at(relaySystem, `{"Name":"RELAY_Baseboard_0","PowerState":"On"}`),
		at(chassis, listing(chassis, relayChassis)),
		relayedAt(relayChassis, "", `{"Links":{"Processors":[`+odata(relayGPU)+`]}}`),
		relayedAt(relayGPU, "", processor("GPU", relayPorts)),
		relayedAt(relayPorts, "", listing(relayPorts)),
	})...)
}

func TestQueryProbes(t *testing.T) {
	t.Run("T-CAP-054", func(t *testing.T) {
		b := gpuTree(t, "Baseboard RELAY_0", "Baseboard 0")
		d := probesOf(t, b)
		lines := d.Requests
		for _, form := range []string{"?$expand=.($levels=2)", "?$expand=.($levels=3)", "?$expand=.($levels=1)"} {
			if !slices.ContainsFunc(lines, func(l capdir.Request) bool {
				return l.Phase == "probe" && strings.HasSuffix(l.URL, form) && count(b.Log(), "GET", l.URL) == 1
			}) {
				t.Errorf("no probe sent the exporter's form %s", form)
			}
		}
	})

	t.Run("T-CAP-052", func(t *testing.T) {
		b := relayTree(t)
		d := probesOf(t, b)
		for _, raw := range []string{relayPorts + "?$expand=.($levels=2)", relayGPU + "?$expand=.($levels=3)"} {
			if n := count(b.Log(), "GET", raw); n != 1 {
				t.Errorf("the stub saw %s %d times, want once, as written", raw, n)
			}
			if l := lineFor(t, d, "GET", raw); l.Phase != "probe" {
				t.Errorf("the line of %s has phase %q, want probe", raw, l.Phase)
			}
		}
		if lineOf(d, "ports-expand-2").Target != relayPorts || lineOf(d, "processor-expand-3").Target != relayGPU {
			t.Errorf("probes.jsonl %+v, want the relay's GPU's Ports, then the GPU", d.Probes)
		}
	})

	t.Run("T-CAP-053", func(t *testing.T) {
		const page = "<html><body><h1>404 Not Found</h1></body></html>\n"
		const expanded = "{\n  \"Id\": \"ACC_1\",\n  \"ProcessorType\": \"GPU\",\n  \"Ports\": {\"Members\": []}\n}"
		refusal := []wire.Header{{Name: "Content-Type", Value: "text/html"}, {Name: "Content-Length",
			Value: strconv.Itoa(len(page))}}
		refused := answer("GET", relayPorts, 0, 404, refusal, page)
		refused.Match.Query = expand2[1:]
		b := relayTree(t, refused, relayedAt(relayGPU, expand3[1:], expanded))
		d := probesOf(t, b)
		for _, c := range []struct {
			url, body, file string
			status          int
			headers         [][2]string
		}{
			{relayPorts + expand2, page, ".html", 404, [][2]string{{"Content-Type", "text/html"},
				{"Content-Length", strconv.Itoa(len(page))}}},
			{relayGPU + expand3, expanded, ".json", 200, [][2]string{{"Content-Type", "application/json"},
				{"Content-Length", strconv.Itoa(len(expanded))}, {"ETag", `"9c1e2f0a"`}, {"Pragma", "no-cache"},
				{"Allow", "GET, PATCH"}, {"Allow", "GET, PATCH"}, {"Cache-Control", "private"}}},
		} {
			l := lineFor(t, d, "GET", c.url)
			if l.Status != c.status || !reflect.DeepEqual(l.RespHeaders, c.headers) || l.Body == nil ||
				l.Body.File != "bodies/"+strconv.Itoa(l.Seq)+c.file {
				t.Errorf("%s recorded as %+v; want status %d, headers %q, body in %s", c.url, l, c.status, c.headers, c.file)
				continue
			}
			if body, err := d.Body(l); err != nil || string(body) != c.body {
				t.Errorf("%s holds %q (%v), want %q", c.url, body, err, c.body)
			}
		}
	})
}

func TestErrorProbes(t *testing.T) {
	t.Run("T-CAP-055", func(t *testing.T) {
		before, after := smallRun()
		t.Run("each sent once as its kind asks, its 401 setting off no re-login", func(t *testing.T) {
			b := smallTree(t, conditional(304))
			d := probesOf(t, b)
			onlyRequests(t, b, slices.Concat(before, smallSent, after)...)
			wantProbeLines(t, d, smallLines(len(before)+1)...)
			probesRecorded(t, d, true)
			log := b.Log()
			token := "stub-session-token-1"
			for i, c := range []struct {
				name, token, conditional string
				status                   int
			}{
				{"unknown-path", token, "", 404},
				{"unknown-chassis", token, "", 404},
				{"no-credentials", "", "", 401},
				{"invalid-token", "", "", 401},
				{"root-no-credentials", "", "", 200},
				{"root-if-none-match", token, firstETag, 304},
			} {
				e, l := log[len(before)+1+i], d.Requests[len(before)+1+i]
				got, hasToken := header(e, "X-Auth-Token")
				inm, hasINM := header(e, "If-None-Match")
				_, hasBasic := header(e, "Authorization")
				switch {
				case c.name == "invalid-token":
					tokens := slices.DeleteFunc(slices.Clone(e.Headers), func(h wire.Header) bool {
						return !strings.EqualFold(h.Name, "X-Auth-Token")
					})
					// The value is fixed, so two runs send the same, and a BMC's lockout can be told from it.
					if len(tokens) != 1 || got != "tyto-probe-invalid-token" || !hasPair(l.ReqHeaders, "X-Auth-Token",
						"<redacted:"+strconv.Itoa(len(got))+">") || strings.Contains(asJSON(t, l), got) {
						t.Errorf("invalid-token sent %q and recorded %q; want one, tyto-probe-invalid-token, recorded"+
							" redacted", tokens, l.ReqHeaders)
					}
				case (c.token != "") != hasToken || got != c.token:
					t.Errorf("%s sent X-Auth-Token %q (%v), want %q", c.name, got, hasToken, c.token)
				}
				if hasBasic || (c.conditional != "") != hasINM || inm != c.conditional {
					t.Errorf("%s sent If-None-Match %q (%v) and Authorization %v; want If-None-Match %q and no Authorization",
						c.name, inm, hasINM, hasBasic, c.conditional)
				}
				if c.conditional != "" && !hasPair(l.ReqHeaders, "If-None-Match", c.conditional) {
					t.Errorf("%s recorded headers %q, want If-None-Match %s", c.name, l.ReqHeaders, c.conditional)
				}
				if l.Status != c.status {
					t.Errorf("%s recorded status %d, want %d", c.name, l.Status, c.status)
				}
				names := []string{"Host"}
				if hasToken {
					names = append(names, "X-Auth-Token")
				}
				if c.conditional != "" {
					names = append(names, "If-None-Match")
				}
				var sentNames []string
				for _, h := range e.Headers {
					sentNames = append(sentNames, h.Name)
				}
				if !slices.Equal(sentNames, names) {
					t.Errorf("%s sent the headers %q, want %q alone", c.name, sentNames, names)
				}
			}
		})

		t.Run("under Basic auth no token is sent, and the invalid one is not applicable", func(t *testing.T) {
			b := smallTree(t, conditional(304))
			r, _ := newRun(t, b)
			r.Probes, r.Auth.Basic = true, true
			clean(t, complete(t, r))
			basicBefore := slices.DeleteFunc(slices.Clone(before), func(q stubbmc.Req) bool { return q.Method != "GET" })
			sent := slices.Delete(slices.Clone(smallSent), 4, 5)
			onlyRequests(t, b, slices.Concat(basicBefore, sent, []stubbmc.Req{get(host1), get(coll)})...)
			first := len(basicBefore) + 1
			wantProbeLines(t, readOut(t, r.Out), slices.Concat(notApplicable("ports-expand-2", "processor-expand-3",
				"sensors-expand-1", "select-id", "top-skip"), []capdir.Probe{sentAs("only", hosts, first),
				sentAs("unknown-path", absent, first+1), sentAs("unknown-chassis", enclosures+"/TytoProbeAbsent", first+2),
				sentAs("no-credentials", hosts, first+3)}, notApplicable("invalid-token"),
				[]capdir.Probe{sentAs("root-no-credentials", "/redfish/v1/", first+4),
					sentAs("root-if-none-match", "/redfish/v1/", first+5)})...)
			for i, e := range b.Log()[len(basicBefore):][:len(sent)] {
				_, hasToken := header(e, "X-Auth-Token")
				_, hasBasic := header(e, "Authorization")
				if wantBasic := i != 3 && i != 4; hasToken || hasBasic != wantBasic {
					t.Errorf("probe request %d, %s, carries a token %v and Basic auth %v; want no token, Basic auth %v",
						i+1, e.Target, hasToken, hasBasic, wantBasic)
				}
			}
			last := len(basicBefore) + len(sent) - 1
			if inm, _ := header(b.Log()[last], "If-None-Match"); inm != firstETag ||
				readOut(t, r.Out).Requests[last].Status != 304 {
				t.Errorf("root-if-none-match sent If-None-Match %q; want %s, answered 304", inm, firstETag)
			}
		})

		for _, trip := range probeHeaderTrips {
			t.Run(trip.name, trip.run)
		}
	})
}

// probeResumes are the cases that need the testhooks build: a run killed among its probes, then resumed.
var probeResumes []trip

// probeHeaderTrips are the cases that need the testhooks build: a header only a probe may carry, given to
// another request.
var probeHeaderTrips []trip

func TestAtMostOnce(t *testing.T) {
	t.Run("T-CAP-022", func(t *testing.T) {
		t.Run("a probe that fails is backed off and checked, never sent again, and its 401 is kept", inBubble(func(t *testing.T) {
			const base, ceiling = 3 * time.Second, 10 * time.Second
			stalled := delayed(at(hosts, "{}"), 2*probeTimeout)
			stalled.Match.Query = "only"
			b := smallTree(t, stalled, busy(absent, 0), fault("GET", enclosures+"/TytoProbeAbsent", 0, stubbmc.FaultReset),
				conditional(401), busyWith("/redfish/v1/", 4, 500), busyWith("/redfish/v1/", 5, 500), busy("/redfish/v1/", 7))
			r, _ := newRun(t, b)
			r.Probes = true
			r.Limits.BackoffBase, r.Limits.BackoffCap = base, ceiling
			clean(t, driven(t, r, b))
			before, after := smallRun()
			own := get(session1)
			sent := slices.Concat(smallSent[:1], []stubbmc.Req{rootAgain, own}, smallSent[1:2], []stubbmc.Req{rootAgain, own},
				smallSent[2:3], []stubbmc.Req{rootAgain, rootAgain, rootAgain}, smallSent[3:6],
				[]stubbmc.Req{rootAgain, own}, smallSent[6:])
			onlyRequests(t, b, slices.Concat(before, sent, after)...)
			d := readOut(t, r.Out)
			first := len(before) + 1
			wantProbeLines(t, d, slices.Concat(notApplicable("ports-expand-2", "processor-expand-3", "sensors-expand-1",
				"select-id", "top-skip"), []capdir.Probe{sentAs("only", hosts, first), sentAs("unknown-path", absent, first+3),
				sentAs("unknown-chassis", enclosures+"/TytoProbeAbsent", first+6), sentAs("no-credentials", hosts, first+10),
				sentAs("invalid-token", hosts, first+11), sentAs("root-no-credentials", "/redfish/v1/", first+12),
				sentAs("root-if-none-match", "/redfish/v1/", first+15)})...)
			for i, want := range []struct {
				phase  capdir.Phase
				status int
				err    string
			}{{"probe", 0, "timeout"}, {"health", 200, ""}, {"session", 200, ""}, {"probe", 503, ""}, {"health", 200, ""},
				{"session", 200, ""}, {"probe", 0, "reset"}, {"health", 500, ""}, {"health", 500, ""}, {"health", 200, ""},
				{"probe", 401, ""}, {"probe", 401, ""}, {"probe", 503, ""}, {"health", 200, ""}, {"session", 200, ""},
				{"probe", 401, ""}} {
				l := d.Requests[first-1+i]
				if l.Phase != want.phase || l.Status != want.status || l.Error != want.err || l.Resent || l.From != "" {
					t.Errorf("line %d, %s, has phase %q, status %d, error %q, resent %v, from %q; want %s, %d, %q, not resent,"+
						" no from", l.Seq, l.URL, l.Phase, l.Status, l.Error, l.Resent, l.From, want.phase, want.status, want.err)
				}
			}
			// The own session's read is an answer, so the count starts over after it; the failed checks raise it to
			// the cap, and the 401s leave it there.
			var waits []time.Duration
			for _, i := range []int{first, first + 3, first + 6, first + 7, first + 8, first + 12} {
				waits = append(waits, b.Log()[i].Arrived.Sub(b.Log()[i-1].Arrived))
			}
			gapsAre(t, "waits before the checks", waits, probeTimeout+base, base, base, 2*base, ceiling, ceiling)
			guardsAre(t, d, capdir.Guards{Backoff: 6})
		}))

		t.Run("after a back-off the own session is read once, through the re-login path, before a credentialed probe",
			func(t *testing.T) {
				const base = 3 * time.Second
				busyOnly := busyHeaders("", 0, 503)
				busyOnly.Match.Query = "only"
				unauthorised := func(path string) stubbmc.Rule {
					return answer("GET", path, 0, 401, []wire.Header{{Name: "Content-Length", Value: "0"}}, "")
				}
				before, after := smallRun()
				own, own2 := get(session1), get(coll+"/2")
				relogged := []stubbmc.Req{post(coll), remove(session1)}
				for _, c := range []struct {
					name     string
					first    []stubbmc.Rule
					middle   []stubbmc.Req
					ended    string
					waits    []time.Duration
					replaced bool // the read re-logged in, so what follows has the second session
				}{
					{"its failure is backed off as any GET, and read again, no second read after", []stubbmc.Rule{busyOnly,
						nth(busy(session1, 0), 1)}, []stubbmc.Req{rootAgain, own, rootAgain, own}, "complete",
						[]time.Duration{base, 2 * base}, false},
					// A re-login says nothing of whether the BMC has recovered, so the count runs on.
					{"an idled-out session is replaced, and not read again", []stubbmc.Rule{busyOnly, busy(absent, 0),
						nth(unauthorised(session1), 1)}, slices.Concat([]stubbmc.Req{rootAgain, own}, relogged,
						[]stubbmc.Req{smallSent[1], rootAgain, own2}), "complete", []time.Duration{base, 2 * base}, true},
					{"a second 401 within the window, and one to what the run had read, stops the run", []stubbmc.Rule{busyOnly,
						busy(absent, 0), unauthorised(coll + "/*"), nth(unauthorised(coll), 2)}, slices.Concat(
						[]stubbmc.Req{rootAgain, own}, relogged, []stubbmc.Req{smallSent[1], rootAgain, own2, get(coll)}), "auth",
						[]time.Duration{base, 2 * base}, true},
				} {
					t.Run(c.name, inBubble(func(t *testing.T) {
						b := smallTree(t, c.first...)
						r, _ := newRun(t, b)
						r.Probes = true
						r.Limits.BackoffBase, r.Limits.BackoffCap = base, time.Minute
						res := driven(t, r, b)
						checks := rootGaps(b.Log()) // the root probes follow these checks
						gapsAre(t, "waits before the checks", checks[:min(len(checks), len(c.waits))], c.waits...)
						if c.ended == "auth" {
							ended(t, res, r.Out.Path, 11, "auth")
							onlyRequests(t, b, slices.Concat(before, smallSent[:1], c.middle,
								[]stubbmc.Req{remove(coll + "/2")})...)
							return
						}
						clean(t, res)
						rest, tail, token := smallSent[1:], after, "stub-session-token-1"
						if c.replaced {
							rest, token = smallSent[2:], "stub-session-token-2"
							tail = []stubbmc.Req{get(host1), get(coll), remove(coll + "/2")}
						}
						onlyRequests(t, b, slices.Concat(before, smallSent[:1], c.middle, rest, tail)...)
						if got, _ := header(b.Log()[len(before)+1+len(c.middle)], "X-Auth-Token"); got != token {
							t.Errorf("the probe after the read carried the token %q, want %q", got, token)
						}
					}))
				}
			})

		t.Run("a probe never written is sent once more after the check, and no more", func(t *testing.T) {
			before, after := smallRun()
			own := get(session1)
			for _, c := range []struct {
				name     string
				refuse   int // the dial refused, from 1
				tlsFails []int
				middle   []stubbmc.Req
				lines    []string // only's lines' errors, the last the one probes.jsonl names
			}{
				{"a refused dial", 2, nil, []stubbmc.Req{rootAgain, own, smallSent[0]}, []string{"refused", ""}},
				{"two failed handshakes", 0, []int{2, 4}, []stubbmc.Req{rootAgain, own, rootAgain, own},
					[]string{"tls handshake failed", "tls handshake failed"}},
			} {
				t.Run(c.name, inBubble(func(t *testing.T) {
					b := serveBare(t, func(sc *stubbmc.Script) {
						sc.Rules = append(sc.Rules, smallRules()...)
						for _, n := range c.tlsFails {
							sc.Connections = append(sc.Connections, stubbmc.ConnRule{Ordinal: n, Fault: stubbmc.ConnTLSFail})
						}
					})
					r, d := newRun(t, b)
					r.Probes = true
					dialled := 0
					r.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
						if dialled++; dialled == c.refuse {
							return nil, syscall.ECONNREFUSED
						}
						return d.dial(ctx, network, addr)
					}
					clean(t, driven(t, r, b))
					onlyRequests(t, b, slices.Concat(before, c.middle, smallSent[1:], after)...)
					out := readOut(t, r.Out)
					lines := linesOf(out, "GET", hosts+"?only")
					var errs []string
					for _, l := range lines {
						errs = append(errs, l.Error)
					}
					if !slices.Equal(errs, c.lines) {
						t.Fatalf("only's lines have errors %q, want %q", errs, c.lines)
					}
					if l := lineOf(out, "only"); l.Seq == nil || *l.Seq != lines[len(lines)-1].Seq {
						t.Errorf("only's probes.jsonl line %+v, want it to name its last line, %d", l, lines[len(lines)-1].Seq)
					}
				}))
			}
		})

		t.Run("under Basic auth no own session is read", inBubble(func(t *testing.T) {
			b := smallTree(t, busy(absent, 0))
			r, _ := newRun(t, b)
			r.Probes, r.Auth.Basic = true, true
			clean(t, driven(t, r, b))
			before, _ := smallRun()
			basicBefore := slices.DeleteFunc(slices.Clone(before), func(q stubbmc.Req) bool { return q.Method != "GET" })
			sent := slices.Delete(slices.Clone(smallSent), 4, 5)
			onlyRequests(t, b, slices.Concat(basicBefore, sent[:2], []stubbmc.Req{rootAgain}, sent[2:],
				[]stubbmc.Req{get(host1), get(coll)})...)
			lines := readOut(t, r.Out).Requests
			for _, l := range lines[slices.IndexFunc(lines, func(l capdir.Request) bool { return l.Phase == "probe" })+1:] {
				if l.Phase == "session" && l.URL != coll {
					t.Errorf("line %d, phase session, is %s %q; with no session, none is read", l.Seq, l.Method, l.URL)
				}
			}
		}))

		t.Run("a back-off is carried past uncredentialed probes to the next credentialed one", inBubble(func(t *testing.T) {
			b := smallTree(t, fault("GET", enclosures+"/TytoProbeAbsent", 0, stubbmc.FaultReset))
			r, _ := newRun(t, b)
			r.Probes = true
			clean(t, driven(t, r, b))
			before, after := smallRun()
			onlyRequests(t, b, slices.Concat(before, smallSent[:3], []stubbmc.Req{rootAgain}, smallSent[3:6],
				[]stubbmc.Req{get(session1)}, smallSent[6:], after)...)
		}))

		t.Run("each probe on a new connection, the one before closed by the run after the pacing wait",
			inBubble(func(t *testing.T) {
				const interval = 5 * time.Second
				b := smallTree(t)
				r, _ := newRun(t, b)
				r.Probes, r.Limits.Interval = true, interval
				clean(t, driven(t, r, b))
				before, after := smallRun()
				onlyRequests(t, b, slices.Concat(before, smallSent, after)...)
				log, lines := b.Log(), readOut(t, r.Out).Requests
				for i := len(before); i < len(before)+len(smallSent); i++ {
					e, prev := log[i], log[i-1]
					if e.ConnID == prev.ConnID || lines[i].Reused {
						t.Errorf("%s went on connection %d, reused %v, as the request before it", e.Target, e.ConnID,
							lines[i].Reused)
						continue
					}
					closed := func(events []stubbmc.ConnEvent) bool {
						return slices.ContainsFunc(events, func(c stubbmc.ConnEvent) bool {
							return c.ConnID == prev.ConnID && c.Kind == stubbmc.EventClose
						})
					}
					if err := b.WaitEvents(closed, wallLimit(t)); err != nil {
						t.Fatalf("connection %d, before %s, never closed: %v", prev.ConnID, e.Target, err)
					}
					events := b.Events()
					c := events[slices.IndexFunc(events, func(c stubbmc.ConnEvent) bool {
						return c.ConnID == prev.ConnID && c.Kind == stubbmc.EventClose
					})]
					if c.By != stubbmc.SideClient || c.At.Before(prev.Arrived.Add(interval)) {
						t.Errorf("connection %d closed by %s at %v, want by the run, the pacing wait after %v", prev.ConnID, c.By,
							c.At.Sub(epoch), prev.Arrived.Sub(epoch))
					}
				}
			}))

		t.Run("a probe's new connection is held to the pin", func(t *testing.T) {
			cert, leaf := testCertificate(t)
			sum := sha256.Sum256(leaf.Raw)
			before, _ := smallRun()
			b := serveBare(t, func(sc *stubbmc.Script) {
				sc.Rules = append(sc.Rules, smallRules()...)
				withCertificate(cert)(sc)
				sc.TLS.Swap = &stubbmc.Swap{Ordinal: len(before) + 1}
			})
			r, _ := newRun(t, b)
			r.Probes, r.Pin = true, sum[:]
			ended(t, complete(t, r), r.Out.Path, 3, "pin")
			onlyRequests(t, b, before...)
		})

		t.Run("a probe waits --probe-timeout, and the health check after it --timeout", inBubble(func(t *testing.T) {
			slow := delayed(at(hosts, "{}"), timeout+time.Second)
			slow.Match.Query = "only"
			stalled := delayed(answer("GET", absent, 0, 404, []wire.Header{{Name: "Content-Length", Value: "0"}}, ""),
				2*probeTimeout)
			b := smallTree(t, slow, stalled, nth(delayed(at("/redfish/v1/", "{}"), 2*probeTimeout), 2))
			r, _ := newRun(t, b)
			r.Probes = true
			clean(t, driven(t, r, b))
			d := readOut(t, r.Out)
			checks := linesOf(d, "GET", "/redfish/v1/")
			for _, c := range []struct {
				what string
				line capdir.Request
				err  string
				took time.Duration
			}{
				{"only, answered past --timeout", lineFor(t, d, "GET", hosts+"?only"), "", timeout + time.Second},
				{"unknown-path, stalled", lineFor(t, d, "GET", absent), "timeout", probeTimeout},
				{"the stalled check after it", checks[1], "timeout", timeout},
			} {
				if c.line.Error != c.err || c.line.Timing.Total != int(c.took.Milliseconds()) {
					t.Errorf("%s: error %q after %d ms, want %q after %d", c.what, c.line.Error, c.line.Timing.Total, c.err,
						c.took.Milliseconds())
				}
			}
		}))

		t.Run("a probe's handshake that stalls is held to --timeout, not --probe-timeout", inBubble(func(t *testing.T) {
			before, _ := smallRun()
			b := serveBare(t, func(sc *stubbmc.Script) {
				sc.Rules = append(sc.Rules, smallRules()...)
				sc.Connections = []stubbmc.ConnRule{{Ordinal: 2, Fault: stubbmc.ConnSilent}}
			})
			r, _ := newRun(t, b)
			r.Probes = true
			clean(t, driven(t, r, b))
			lines := linesOf(readOut(t, r.Out), "GET", hosts+"?only")
			if len(lines) != 2 || lines[0].Error != "timeout" || lines[0].Timing.Total != int(timeout.Milliseconds()) ||
				lines[0].Seq != len(before)+1 {
				t.Errorf("only's lines %+v, want the stalled one timed out after %v, then the one sent again", lines, timeout)
			}
		}))

		t.Run("the back-off count runs on past the probes", inBubble(func(t *testing.T) {
			const base = 3 * time.Second
			b := smallTree(t, conditional(503), busy(host1, 3))
			r, _ := newRun(t, b)
			r.Probes = true
			r.Limits.BackoffBase, r.Limits.BackoffCap = base, time.Minute
			clean(t, driven(t, r, b))
			before, after := smallRun()
			onlyRequests(t, b, slices.Concat(before, smallSent, []stubbmc.Req{rootAgain, get(host1), rootAgain}, after)...)
			gapsAre(t, "waits before the checks", rootGaps(b.Log())[len(rootGaps(b.Log()))-2:], base, 2*base)
		}))

		t.Run("with the probes off, none is sent", func(t *testing.T) {
			before, after := smallRun()
			b := smallTree(t)
			r, _ := newRun(t, b)
			clean(t, complete(t, r))
			onlyRequests(t, b, slices.Concat(before, after)...)
			d := readOut(t, r.Out)
			probesRecorded(t, d, false)
			wantProbeLines(t, d)
		})

		t.Run("the command sends them unless --no-probes, from the flag or the file", func(t *testing.T) {
			withCredentials(t)
			for _, off := range []bool{false, true} {
				b := serve(t, nil)
				args := cliArgs(t, "https://"+b.Addr(), "plat", "--out", filepath.Join(t.TempDir(), "out"))
				if off {
					args = append(args, "--no-probes")
				}
				if got := command(t, args...); got.code != 0 {
					t.Fatalf("command exited %d, want 0 (stderr %q)", got.code, got.stderr)
				}
				if n, want := count(b.Log(), "GET", absent), map[bool]int{false: 1, true: 0}[off]; n != want {
					t.Errorf("--no-probes %v: the stub saw %s %d times, want %d", off, absent, n, want)
				}
			}
			enabled := func(t *testing.T, want bool, args ...string) {
				t.Helper()
				if _, c := unreachable(t, args...); c.Probes != (capdir.Probes{Catalogue: 1, Enabled: want}) {
					t.Errorf("%q: capture.json probes %+v, want catalogue 1, enabled %v", args, c.Probes, want)
				}
			}
			enabled(t, true)
			enabled(t, false, "--no-probes")
			enabled(t, false, "--config", writeConfig(t, "no-probes: TRUE\n"))
			enabled(t, true, "--no-probes=false")
			b := serve(t, nil)
			out := filepath.Join(t.TempDir(), "out")
			for _, v := range []string{"yes", "on", `""`} {
				usage(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--config",
					writeConfig(t, "no-probes: "+v+"\n"))...)
			}
			nothingReached(t, b, out)
		})
		for _, trip := range probeResumes {
			t.Run(trip.name, trip.run)
		}
		if len(probeResumes) == 0 {
			t.Run("killed after three probes and resumed", func(t *testing.T) {
				t.Skip("only a build with -tags testhooks can kill a run")
			})
		}
	})
}

func TestProbeRecorded(t *testing.T) {
	t.Run("T-CAP-056", func(t *testing.T) {
		t.Run("a probe's line meets every rule a crawl line does", probeLineRecorded)
		t.Run("probes.jsonl that cannot be written stops the run as a write error, after the logout",
			inBubble(func(t *testing.T) {
				b := smallTree(t)
				r, _ := newRun(t, b)
				r.Probes, r.Limits.Interval = true, time.Second
				w := launchWatched(t, t.Context(), r, b)
				w.reach(t, sent("GET", absent))
				restore := unappendable(t, r.Out.Path, "probes.jsonl")
				res := w.finish(t)
				restore()
				ended(t, res, r.Out.Path, 10, "write-error")
				lastIs(t, b, "DELETE", session1)
			}))
	})
}

func probeLineRecorded(t *testing.T) {
	const page = "<!DOCTYPE html><html><body>Not here</body></html>"
	headers := []wire.Header{{Name: "Content-Type", Value: "text/html; charset=utf-8"}, {Name: "X-Frame", Value: "deny"},
		{Name: "Set-Cookie", Value: "a=1"}, {Name: "x-frame", Value: "DENY"}, {Name: "Set-Cookie", Value: "b=22"},
		{Name: "Content-Length", Value: strconv.Itoa(len(page))}}
	b := smallTree(t, answer("GET", absent, 0, 404, headers, page))
	d := probesOf(t, b)
	i := slices.IndexFunc(d.Probes, func(p capdir.Probe) bool { return p.ID == "unknown-path" })
	if i < 0 || d.Probes[i].Seq == nil || *d.Probes[i].Seq < 1 || *d.Probes[i].Seq > len(d.Requests) {
		t.Fatalf("probes.jsonl %+v names no line of requests.jsonl for unknown-path", d.Probes)
	}
	l := d.Requests[*d.Probes[i].Seq-1]
	digest := sha256.Sum256([]byte(page))
	want := capdir.Request{Seq: *d.Probes[i].Seq, Phase: "probe", Method: "GET", URL: absent,
		ReqHeaders: [][2]string{{"Host", b.Addr()}, {"X-Auth-Token", "<redacted:20>"}}, Status: 404, Reason: "Not Found",
		RespHeaders: [][2]string{{"Content-Type", "text/html; charset=utf-8"}, {"X-Frame", "deny"},
			{"Set-Cookie", "<redacted:3>"}, {"x-frame", "DENY"}, {"Set-Cookie", "<redacted:4>"},
			{"Content-Length", strconv.Itoa(len(page))}},
		Body: &capdir.Body{File: "bodies/" + strconv.Itoa(*d.Probes[i].Seq) + ".html", Len: len(page),
			SHA256: hex.EncodeToString(digest[:])},
		Timing: l.Timing, Reused: l.Reused}
	if !reflect.DeepEqual(l, want) {
		t.Errorf("unknown-path's line\n%s\nwant\n%s", asJSON(t, l), asJSON(t, want))
	}
	if body, err := d.Body(l); err != nil || string(body) != page {
		t.Errorf("unknown-path's body %q (%v), want %q", body, err, page)
	}
}

// targetCase is a tree of the root and rules given, and the probes' targets wanted: a probe absent from
// want is not looked at, and one wanted at "" is not applicable. No request may name a path in never.
type targetCase struct {
	name  string
	root  string
	etag  string // the root's ETag line, raw, when it has one
	rules []stubbmc.Rule
	want  map[capdir.ProbeID]string
	never []string
}

// linksRoot is a root linking each path under its key, in the order given: key, path, key, path.
func linksRoot(pairs ...string) string {
	root := `{"@odata.id":"/redfish/v1/"`
	for i := 0; i+1 < len(pairs); i += 2 {
		root += `,"` + pairs[i] + `":` + odata(pairs[i+1])
	}
	return root + "}"
}

func systemsRoot(more string) string {
	return `{"@odata.id":"/redfish/v1/","Systems":` + odata("/redfish/v1/Systems") + more + `}`
}

// hostWith is a system named name, in a body that keys its name as key, whose processors are procs.
func hostWith(id, key, name string, procs ...string) []stubbmc.Rule {
	return []stubbmc.Rule{at(id, `{"`+key+`":"`+name+`","PowerState":"On","Processors":`+odata(id+"/Processors")+`}`),
		at(id+"/Processors", listing(id+"/Processors", procs...))}
}

func targetRules(t *testing.T) {
	const s1, s2 = "/redfish/v1/Systems/1", "/redfish/v1/Systems/2"
	g1, g2 := s1+"/Processors/G", s2+"/Processors/G"
	systems := at("/redfish/v1/Systems", listing("/redfish/v1/Systems", s2, s1))
	relayGPUWithPorts := func(ports string) []stubbmc.Rule {
		return slices.Concat([]stubbmc.Rule{systems, at(g1, processor("GPU", ports))}, hostWith(s1, "Name", "RELAY_1", g1),
			hostWith(s2, "Name", "Host"))
	}
	gpuBody := func(ports string) string {
		return `{"@odata.type":"#Processor.v1_24_0.Processor","ProcessorType":"GPU",` + ports + `}`
	}
	for _, c := range []targetCase{
		{name: "Ports an event stream link tainted first", root: systemsRoot(`,"EventService":{"ServerSentEventUri":"` +
			g1 + `/Ports"}`), rules: relayGPUWithPorts(g1 + "/Ports"), want: map[capdir.ProbeID]string{"ports-expand-2": "",
			"processor-expand-3": g1}, never: []string{g1 + "/Ports"}},
		{name: "Ports at the run's own session", root: systemsRoot(""), rules: relayGPUWithPorts(session1),
			want: map[capdir.ProbeID]string{"ports-expand-2": ""}, never: []string{session1}},
		{name: "Ports below a top-level key", root: systemsRoot(""), rules: slices.Concat(
			[]stubbmc.Rule{at(g1, gpuBody(`"Oem":{"Ports":`+odata(g1+"/Ports")+`}`))},
			relayGPUWithPorts("")),
			want: map[capdir.ProbeID]string{"ports-expand-2": ""}},
		{name: "Ports keyed in lower case", root: systemsRoot(""), rules: slices.Concat(
			[]stubbmc.Rule{at(g1, gpuBody(`"ports":`+odata(g1+"/Ports")))},
			relayGPUWithPorts("")), want: map[capdir.ProbeID]string{"ports-expand-2": ""}},
		{name: "Ports given twice is none", root: systemsRoot(""), rules: slices.Concat(
			[]stubbmc.Rule{at(g1, gpuBody(`"Ports":`+odata(g1+"/A")+`,"Ports":`+odata(g1+"/B")))},
			relayGPUWithPorts("")),
			want: map[capdir.ProbeID]string{"ports-expand-2": ""}},
		{name: "Systems and Chassis keyed in lower case", root: `{"@odata.id":"/redfish/v1/","systems":` +
			odata("/redfish/v1/Systems") + `,"chassis":` + odata(chassis) + `}`,
			want: map[capdir.ProbeID]string{"no-credentials": "", "invalid-token": "", "unknown-chassis": ""}},
		{name: "Systems tainted, Chassis at the own session", root: systemsRoot(`,"Image":"/redfish/v1/Systems","Chassis":` +
			odata(session1)), want: map[capdir.ProbeID]string{"no-credentials": "", "invalid-token": "", "unknown-chassis": ""}},
		{name: "Chassis with a trailing slash", root: systemsRoot(`,"Chassis":` + odata(chassis+"/")),
			want: map[capdir.ProbeID]string{"unknown-chassis": chassis + "/TytoProbeAbsent"}},
		{name: "the relay's name keyed in lower case", root: systemsRoot(""), rules: slices.Concat([]stubbmc.Rule{systems,
			at(g1, processor("GPU", "")), at(g2, processor("GPU", ""))}, hostWith(s1, "name", "RELAY_1", g1),
			hostWith(s2, "Name", "Host", g2)), want: map[capdir.ProbeID]string{"processor-expand-3": g2}},
		{name: "the relay's name given twice counts as given last", root: systemsRoot(""), rules: slices.Concat(
			[]stubbmc.Rule{systems, at(g1, processor("GPU", "")), at(g2, processor("GPU", "")),
				at(s1, `{"Name":"RELAY_1","Name":"Host","PowerState":"On","Processors":`+odata(s1+"/Processors")+`}`),
				at(s1+"/Processors", listing(s1+"/Processors", g1))}, hostWith(s2, "Name", "Host", g2)),
			want: map[capdir.ProbeID]string{"processor-expand-3": g2}},
		{name: "a relay's member path with a trailing slash", root: systemsRoot(""), rules: slices.Concat(
			[]stubbmc.Rule{at("/redfish/v1/Systems", listing("/redfish/v1/Systems", s2, s1+"/")),
				at(g1, processor("GPU", "")), at(g2, processor("GPU", ""))},
			[]stubbmc.Rule{at(s1+"/", `{"Name":"RELAY_1","PowerState":"On","Processors":`+odata(s1+"/Processors")+`}`),
				at(s1+"/Processors", listing(s1+"/Processors", g1))}, hostWith(s2, "Name", "Host", g2)),
			want: map[capdir.ProbeID]string{"processor-expand-3": g1}},
		{name: "a relay's path inside another GPU's", root: systemsRoot(""), rules: slices.Concat(
			[]stubbmc.Rule{systems, at(g2, processor("GPU", "")), at("/redfish/v1/Oem"+g1, processor("GPU", ""))},
			hostWith(s1, "Name", "RELAY_1", "/redfish/v1/Oem"+g1), hostWith(s2, "Name", "Host", g2)),
			want: map[capdir.ProbeID]string{"processor-expand-3": g2}},
		{name: "a ProcessorType that holds GPU", root: systemsRoot(""), rules: slices.Concat(
			[]stubbmc.Rule{systems, at(g1, processor("GPUx", "")), at(g2, processor("GPU", ""))},
			hostWith(s1, "Name", "RELAY_1", g1), hostWith(s2, "Name", "Host", g2)),
			want: map[capdir.ProbeID]string{"processor-expand-3": g2}},
		{name: "with no relay, Ports from any GPU that links them", root: systemsRoot(""), rules: slices.Concat(
			[]stubbmc.Rule{at("/redfish/v1/Systems", listing("/redfish/v1/Systems", s2)), at(g2, processor("GPU", "")),
				at(g2+"2", processor("GPU", g2+"2/Ports"))}, hostWith(s2, "Name", "Host", g2, g2+"2")),
			want: map[capdir.ProbeID]string{"ports-expand-2": g2 + "2/Ports", "processor-expand-3": g2}},
		{name: "a Many read through a query", root: `{"@odata.id":"/redfish/v1/","Paged":` +
			odata("/redfish/v1/Paged?$skip=0") + `,"Systems":` + odata("/redfish/v1/Systems") + `}`,
			rules: slices.Concat([]stubbmc.Rule{systems, at("/redfish/v1/Paged", listing("/redfish/v1/Paged", s1, s2))},
				hostWith(s1, "Name", "Host"), hostWith(s2, "Name", "Host")),
			want: map[capdir.ProbeID]string{"select-id": "/redfish/v1/Systems"}},
		{name: "the session collection, read first, is no One", root: linksRoot("Sessions", coll, "Systems",
			"/redfish/v1/Systems"), rules: slices.Concat([]stubbmc.Rule{at("/redfish/v1/Systems",
			listing("/redfish/v1/Systems", s1))}, hostWith(s1, "Name", "Host")),
			want: map[capdir.ProbeID]string{"only": "/redfish/v1/Systems"}, never: []string{coll + "?"}},
		{name: "a session collection named with a trailing slash, read first, is no One",
			root: `{"@odata.id":"/redfish/v1/","X":` + odata(coll) + `,"Links":{"Sessions":` + odata(coll+"/") +
				`},"Systems":` + odata("/redfish/v1/Systems") + `}`, rules: slices.Concat([]stubbmc.Rule{at("/redfish/v1/Systems",
				listing("/redfish/v1/Systems", s1))}, hostWith(s1, "Name", "Host")),
			want: map[capdir.ProbeID]string{"only": "/redfish/v1/Systems"}},
		{name: "Chassis tainted", root: systemsRoot(`,"Chassis":` + odata(chassis) + `,"Image":"` + chassis + `"`),
			want: map[capdir.ProbeID]string{"unknown-chassis": ""}},
		{name: "Chassis the session collection in another case and a trailing slash",
			root: systemsRoot(`,"Chassis":` + odata("/redfish/v1/sessionservice/sessions/")),
			want: map[capdir.ProbeID]string{"unknown-chassis": ""}},
		{name: "the absent paths tainted", root: systemsRoot(`,"EventService":{"ServerSentEventUri":"` + absent +
			`"},"Chassis":` + odata(chassis) + `,"Image":"` + chassis + `/TytoProbeAbsent"`),
			want:  map[capdir.ProbeID]string{"unknown-path": "", "unknown-chassis": ""},
			never: []string{absent, chassis + "/Tyto"}},
		{name: "a percent-encoded Sensors read first", root: linksRoot("X", "/redfish/v1/S%65nsors", "Y",
			"/redfish/v1/Sensors"), rules: []stubbmc.Rule{
			at("/redfish/v1/S%65nsors", `{"@odata.type":"#SensorCollection.SensorCollection","Members":[]}`),
			at("/redfish/v1/Sensors", `{"@odata.type":"#SensorCollection.SensorCollection","Members":[]}`)},
			want: map[capdir.ProbeID]string{"sensors-expand-1": "/redfish/v1/Sensors"}},
		{name: "a GPU outside /redfish/v1/ read first", root: linksRoot("X", "/redfish/Other/G", "Systems",
			"/redfish/v1/Systems"), rules: slices.Concat([]stubbmc.Rule{at("/redfish/v1/Systems",
			listing("/redfish/v1/Systems", s2)), at("/redfish/Other/G", processor("GPU", "")), at(g2, processor("GPU", ""))},
			hostWith(s2, "Name", "Host", g2)), want: map[capdir.ProbeID]string{"processor-expand-3": g2}},
		{name: "One tainted after it was read", root: linksRoot("X", "/redfish/v1/Lone", "Y", "/redfish/v1/Later"),
			rules: []stubbmc.Rule{at("/redfish/v1/Lone", listing("/redfish/v1/Lone", s1)),
				at("/redfish/v1/Later", `{"Image":"/redfish/v1/Lone"}`)},
			want: map[capdir.ProbeID]string{"only": ""}, never: []string{"/redfish/v1/Lone?"}},
		{name: "Many tainted after it was read", root: linksRoot("X", "/redfish/v1/Pair", "Y", "/redfish/v1/Later"),
			rules: []stubbmc.Rule{at("/redfish/v1/Pair", listing("/redfish/v1/Pair", s1, s2)),
				at("/redfish/v1/Later", `{"Image":"/redfish/v1/Pair"}`)},
			want: map[capdir.ProbeID]string{"select-id": "", "top-skip": ""}, never: []string{"/redfish/v1/Pair?"}},
		{name: "Sensors tainted after it was read", root: linksRoot("X", "/redfish/v1/Sensors", "Y", "/redfish/v1/Later"),
			rules: []stubbmc.Rule{at("/redfish/v1/Sensors", `{"@odata.type":"#SensorCollection.SensorCollection",`+
				`"Members":[]}`), at("/redfish/v1/Later", `{"Image":"/redfish/v1/Sensors"}`)},
			want: map[capdir.ProbeID]string{"sensors-expand-1": ""}, never: []string{"/redfish/v1/Sensors?"}},
		{name: "a GPU whose own body taints its key", root: linksRoot("X", g2),
			rules: []stubbmc.Rule{at(g2, gpuBody(`"Image":"`+g2+`"`))},
			want:  map[capdir.ProbeID]string{"processor-expand-3": ""}, never: []string{g2 + "?"}},
		{name: "the service root tainted still takes the root probes", root: systemsRoot(`,"Image":"/redfish/v1/"`),
			etag: `ETag: "r1"`, want: map[capdir.ProbeID]string{"root-no-credentials": "/redfish/v1/",
				"root-if-none-match": "/redfish/v1/"}},
		{name: "an ETag holding a control byte", root: systemsRoot(""), etag: "ETag: \"a\tb\"",
			want: map[capdir.ProbeID]string{"root-if-none-match": ""}},
		{name: "an ETag not UTF-8", root: systemsRoot(""), etag: "ETag: \"\xff\"",
			want: map[capdir.ProbeID]string{"root-if-none-match": ""}},
		{name: "an ETag over 1 KiB", root: systemsRoot(""), etag: "ETag: \"" + strings.Repeat("e", 1023) + "\"",
			want: map[capdir.ProbeID]string{"root-if-none-match": ""}},
		{name: "an ETag of 1 KiB", root: systemsRoot(""), etag: "ETag: \"" + strings.Repeat("e", 1022) + "\"",
			want: map[capdir.ProbeID]string{"root-if-none-match": "/redfish/v1/"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			headers := []wire.Header{{Name: "Content-Type", Value: "application/json"}}
			if c.etag != "" {
				headers = append(headers, wire.Header{Raw: c.etag})
			}
			headers = append(headers, wire.Header{Name: "Content-Length", Value: strconv.Itoa(len(c.root))})
			b := serveTree(t, slices.Concat([]stubbmc.Rule{answer("GET", "/redfish/v1/", 0, 200, headers, c.root)},
				c.rules)...)
			d := probesOf(t, b)
			for id, w := range c.want {
				l := lineOf(d, id)
				if w == "" && l.Outcome != "not-applicable" || w != "" && (l.Outcome != "sent" || l.Target != w) {
					t.Errorf("%s: %+v, want it aimed at %q", id, l, w)
				}
			}
			for _, e := range b.Log() {
				for _, p := range c.never {
					if e.Method == "GET" && strings.HasPrefix(e.Target, p) {
						t.Errorf("the stub saw GET %.80s", e.Target)
					}
				}
			}
		})
	}
}

// A root that a tolerant reader reads and the strict one refuses may name another session collection to the BMC
// than to the run, so the run ends at it, before it logs in or sends anything else.
func TestRootNotStrict(t *testing.T) {
	for name, root := range map[string]string{
		"an unrelated name given twice": `{"@odata.id":"/redfish/v1/","Oem":{"X":1,"X":2},"Systems":` +
			odata("/redfish/v1/Systems") + `}`,
		"a byte that is not UTF-8": "{\"@odata.id\":\"/redfish/v1/\",\"Name\":\"\xff\"}",
	} {
		t.Run(name, func(t *testing.T) {
			headers := []wire.Header{{Name: "Content-Type", Value: "application/json"},
				{Name: "Content-Length", Value: strconv.Itoa(len(root))}}
			b := serveTree(t, answer("GET", "/redfish/v1/", 0, 200, headers, root))
			r, _ := newRun(t, b)
			res := complete(t, r)
			ended(t, res, r.Out.Path, 4, "policy")
			for _, e := range b.Log() {
				if e.Method != "GET" || e.Target != "/redfish/v1/" {
					t.Errorf("the stub saw %s %.60s after the root", e.Method, e.Target)
				}
			}
		})
	}
}
