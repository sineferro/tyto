// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"encoding/json"
	"strings"
	"testing"
)

// FuzzReadSnapshot holds the node's snapshot reader to its form: what it takes it reads back the same once written
// again, and what it refuses it hands back nothing of.
func FuzzReadSnapshot(f *testing.F) {
	const durable = `{"store":[{"path":"/redfish/v1/Managers/1/NetworkProtocol","pointer":"/HostName","value":"n"}],` +
		`"reports":[{"id":"/r#/MetricValues/0/MetricValue","text":"36","validity":"valid","at":"2026-03-04T05:06:07Z"}],` +
		`"lockdown":true,"accounts":` + oneAccount + `,"nextAccount":2}`
	for _, s := range []string{
		`{"format":1,"machine":{"format":1},"controllers":{"bmc":` + durable + `,"satellite":{"store":[],"reports":[],` +
			`"lockdown":false,"accounts":[],"nextAccount":0}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":` + durable + `,"satellite":{"store":[],"reports":[],` +
			`"lockdown":false,"accounts":[` + strings.Repeat(`{},`, 20) + `{}],"nextAccount":0}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":` + durable + `,"satellite":{"store":[{"path":"/p","pointer":"/a",` +
			`"value":{"a":1,"a":2}}],"reports":[],"lockdown":false,"accounts":[],"nextAccount":0}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":` + strings.Replace(durable, `"nextAccount":2}`,
			`"nextAccount":2,"moved":["/s#/Reading"]}`, 1) + `,"satellite":{"store":[],"reports":[],"lockdown":false,` +
			`"accounts":[],"nextAccount":0}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":` + strings.Replace(durable, `"nextAccount":2}`,
			`"nextAccount":2,"logs":[{"name":"sel","captured":1,"next":3,"entries":[{"id":2,"entry":"e",`+
				`"at":"2026-03-04T05:06:07Z","of":{"key":"l:gpu1.temp0.upper-critical","text":"61.4","limit":"90",`+
				`"gone":true}}]}]}`, 1) + `,"satellite":{"store":[],"reports":[],"lockdown":false,` +
			`"accounts":[],"nextAccount":0}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":` + strings.Replace(durable, `"nextAccount":2}`,
			`"nextAccount":2,"clockAhead":-5000000000,"logs":[{"name":"sel","captured":0,"next":3,"entries":[{"id":2,`+
				`"entry":"","at":"2026-03-04T05:06:07Z","record":"000002000000002000040130015aff80"}],`+
				`"added":"2026-03-04T05:06:07Z","erased":"2026-03-04T05:06:06Z","overflow":true}]}`, 1) +
			`,"satellite":{"store":[],"reports":[],"lockdown":false,"accounts":[],"nextAccount":0}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":` + strings.Replace(durable, `"nextAccount":2}`,
			`"nextAccount":2,"served":"-----BEGIN CERTIFICATE-----\nAA==\n-----END CERTIFICATE-----\n"}`, 1) +
			`,"satellite":{"store":[],"reports":[],"lockdown":false,"accounts":[],"nextAccount":0}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":` + strings.Replace(durable, `"lockedUntil":`,
			`"ipmi":{"user":2,"hadKey":true},"lockedUntil":`, 1) + `,"satellite":{"store":[],"reports":[],"lockdown":false,` +
			`"accounts":[],"nextAccount":0}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":` + strings.Replace(durable, `"nextAccount":2}`,
			`"nextAccount":2,"ipmiUsers":{"users":`+strings.Replace(oneAccount, `"lockedUntil":`,
				`"ipmi":{"user":2,"hadKey":true,"level":3},"lockedUntil":`, 1)+`,"next":2}}`, 1) +
			`,"satellite":{"store":[],"reports":[],"lockdown":false,"accounts":[],"nextAccount":0}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":` + strings.Replace(durable, `"nextAccount":2}`,
			`"nextAccount":2,"ipmiSuites":{"ids":"0311","levels":"2300000000000000"},`+
				`"ipmiBoot":{"count":{"off":false,"resets":""},"clearCMOS":true,"verbosity":2,`+
				`"inProgress":true,"clearing":21,"acknowledged":18,"invalid":16}}`, 1) +
			`,"satellite":{"store":[],"reports":[],"lockdown":false,"accounts":[],"nextAccount":0}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":` + strings.Replace(durable, `"nextAccount":2}`,
			`"nextAccount":2,"ipmiBoot":{"aside":{"of":"ipmi","enabled":"once","target":"Pxe","mode":"UEFI","next":""},`+
				`"count":{"until":"2026-03-04T05:06:07Z","off":true,"resets":"3"}}}`, 1) +
			`,"satellite":{"store":[],"reports":[],"lockdown":false,"accounts":[],"nextAccount":0}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":` + strings.Replace(durable, `"nextAccount":2}`,
			`"nextAccount":2,"ipmiSensors":[{"lun":0,"number":48,"status":8}]}`, 1) +
			`,"satellite":{"store":[],"reports":[],"lockdown":false,"accounts":[],"nextAccount":0}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":` + strings.Replace(strings.Replace(durable, `"nextAccount":2}`,
			`"nextAccount":2,"ipmiSOL":{"enabled":true,"level":2,"accumulate":20,"threshold":1,"retries":7,"retryInterval":10}}`,
			1), `"lockedUntil":`, `"ipmi":{"user":2,"hadKey":true,"noSOL":true},"lockedUntil":`, 1) +
			`,"satellite":{"store":[],"reports":[],"lockdown":false,"accounts":[],"nextAccount":0}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":{"store":[],"reports":[{"id":"e","text":"1","validity":"",` +
			`"at":"2026-03-04T05:06:07Z","shown":"2026-03-04T06:06:07Z"}],"lockdown":false,"accounts":[],"nextAccount":0,` +
			`"dated":[{"key":"host.boot-progress-since","at":"2026-03-04T05:06:07.25Z","shown":"2026-03-04T06:06:07Z"}]},` +
			`"satellite":{"store":[],"reports":[],"lockdown":false,"accounts":[],"nextAccount":0}}}`,
		`{"format":2,"machine":{},"controllers":{"bmc":{},"satellite":{}}}`,
		`{"machine":{},"controllers":{"bmc":{},"satellite":{}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":{},"satellite":{}},"pins":[]}`,
		`{"format":1,"format":1,"machine":{},"controllers":{"bmc":{},"satellite":{}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":{},"dpu":{}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":{"store":[{"value":"x"}]},"satellite":{}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":{"reports":[{"at":"not a time"}]},"satellite":{}}}`,
		`{"format":1,"machine":`, `[]`, ``,
		`{"format":1,"machine":{},"controllers":{"bmc":{},"satellite":{}},"desync":{"bmc":` + heldState + `}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":{},"satellite":{}},"desync":{"bmc":` + heldState + `,"bmc":{}}}`,
		`{"format":1,"machine":{},"controllers":{"bmc":{},"satellite":{}},"desync":{"satellite":` + heldState + `}}`,
	} {
		f.Add([]byte(s))
	}
	limits := map[string]bounds{"bmc": {store: 4, reports: 4, logs: 4}, "satellite": {store: 4, reports: 4}}
	desyncs := map[string]bool{"bmc": true, "satellite": true}
	f.Fuzz(func(t *testing.T, b []byte) {
		got, err := readSnapshot(b, limits, desyncs)
		if err != nil {
			if got.machine != nil || got.controllers != nil || got.desync != nil {
				t.Fatalf("a refused snapshot handed back %q and %+v", got.machine, got.controllers)
			}
			return
		}
		if len(got.controllers) != len(limits) || !json.Valid(got.machine) {
			t.Fatalf("an accepted snapshot read as %q and %+v", got.machine, got.controllers)
		}
		for id, st := range got.desync {
			if !desyncs[id] || st == nil {
				t.Fatalf("an accepted snapshot held %v out of step for %s", st, id)
			}
		}
		out := snapshotAgain(t, got.machine, got.controllers)
		again, err := readSnapshot(out, limits, desyncs)
		if err != nil || string(again.machine) != string(got.machine) ||
			string(snapshotAgain(t, again.machine, again.controllers)) != string(out) {
			t.Fatalf("an accepted snapshot reads otherwise once written again: %v", err)
		}
	})
}
