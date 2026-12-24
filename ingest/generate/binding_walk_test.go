// SPDX-License-Identifier: BSD-3-Clause

package generate

import (
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize/quantity"
)

// The bodies that can be no metric report and no software inventory are not walked for one, and one whose type is
// written behind an escape is.
func TestTypesWalked(t *testing.T) {
	const at, log = "/redfish/v1/TelemetryService/MetricReports/A", "/redfish/v1/Systems/1/LogServices/Log/Entries"
	const definition = "/redfish/v1/TelemetryService/MetricReportDefinitions/A"
	other := quantity.Resource{Path: log, Body: []byte(`{"@odata.type":"#LogEntryCollection.LogEntryCollection","Members":[` +
		strings.Repeat(`{"Id":"1","Message":"text"},`, 1000) + `{}]}`)}
	for name, hash := range map[string]string{"as written": "#", "escaped": `\u0023`} {
		t.Run(name, func(t *testing.T) {
			rs := []quantity.Resource{other,
				{Path: at, Body: []byte(`{"@odata.type":"` + hash + `MetricReport.v1_4_2.MetricReport",` +
					`"MetricReportDefinition":{"@odata.id":"` + definition + `"}}`)},
				{Path: definition, Body: []byte(`{"Schedule":{"RecurrenceInterval":"PT5S"}}`)},
				{Path: "/f", Body: []byte(`{"@odata.type":"` + hash + `SoftwareInventory.v1_4_0.SoftwareInventory",` +
					`"Version":"1.2","RelatedItem":[{"@odata.id":"/part"}]}`)}}
			if got := intervals(rs); len(got) != 1 || got[at].Seconds() != 5 {
				t.Errorf("intervals = %v, want the report's 5 s", got)
			}
			if got := entries(rs); len(got) != 1 || got[0].version != "1.2" {
				t.Errorf("entries = %+v, want the one at version 1.2", got)
			}
		})
	}
	for name, read := range map[string]func(){"intervals": func() { intervals([]quantity.Resource{other}) },
		"entries": func() { entries([]quantity.Resource{other}) }} {
		if n := testing.AllocsPerRun(5, read); n > 100 {
			t.Errorf("%s of a log of 1000 entries allocate %v times", name, n)
		}
	}
}
