// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/controller/belief"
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
				`"at":"2026-03-04T05:06:07Z"}]}]}`, 1) + `,"satellite":{"store":[],"reports":[],"lockdown":false,` +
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
				`"ipmiBoot":{"count":{"off":false,"resets":""},"clearCMOS":true}}`, 1) +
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
	believers := map[answerer.ID]*belief.Machine{answerer.BMC: nil}
	held := map[string]bool{"satellite": true}
	f.Fuzz(func(t *testing.T, b []byte) {
		m, ds, states, aside, err := readSnapshot(b, limits, believers, held)
		if err != nil {
			if m != nil || ds != nil || states != nil || aside != nil {
				t.Fatalf("a refused snapshot handed back %q and %+v", m, ds)
			}
			return
		}
		if len(ds) != len(limits) || !json.Valid(m) || len(states) > len(believers) || states[answerer.BMC] == nil &&
			len(states) > 0 {
			t.Fatalf("an accepted snapshot read as %q and %+v", m, ds)
		}
		for id, st := range aside {
			if !held[id] || st == nil {
				t.Fatalf("an accepted snapshot held %v aside for %s", st, id)
			}
		}
		out := saidAgain(t, m, ds)
		m2, ds2, _, _, err := readSnapshot(out, limits, believers, held)
		if err != nil || string(m2) != string(m) || string(saidAgain(t, m2, ds2)) != string(out) {
			t.Fatalf("an accepted snapshot reads otherwise once written again: %v", err)
		}
	})
}
