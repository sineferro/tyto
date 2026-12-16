// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"net/url"
	"slices"
	"strings"
	"testing"
)

// subscriptionBodies are the subscription bodies of the table, each with what it is read as.
var subscriptionBodies = []struct {
	body, dest, ctx string
	v               Verdict
	prop            string
}{
	{`{"Destination":"http://10.0.0.9:8080/events","Protocol":"Redfish","Context":"c"}`, "http://10.0.0.9:8080/events",
		"c", Passed, ""},
	{`{"Destination":"https://[fd00::9]/e?x=1","EventFormatType":"Event"}`, "https://[fd00::9]/e?x=1", "", Passed, ""},
	{`{"Destination":"http://h/` + strings.Repeat("p", maxDestination-9) + `"}`, "http://h/" +
		strings.Repeat("p", maxDestination-9), "", Passed, ""},
	{`{"Destination":"http://h/","Context":"` + strings.Repeat("c", maxContext) + `"}`, "http://h/",
		strings.Repeat("c", maxContext), Passed, ""},
	{`{"Destination":"http://h/` + strings.Repeat("p", maxDestination-8) + `"}`, "", "", FormatError, "Destination"},
	{`{"Destination":"http://h/","Context":"` + strings.Repeat("c", maxContext+1) + `"}`, "", "", FormatError, "Context"},
	{`{"Protocol":"Redfish"}`, "", "", Unjudged, "Destination"},
	{`{"Destination":"ftp://h/x"}`, "", "", FormatError, "Destination"},
	{`{"Destination":"http:///x"}`, "", "", FormatError, "Destination"},
	{`{"Destination":"http://u:p@h/x"}`, "", "", FormatError, "Destination"},
	{`{"Destination":"/relative"}`, "", "", FormatError, "Destination"},
	{`{"Destination":"http://h/x#frag"}`, "", "", FormatError, "Destination"},
	{`{"Destination":"http://h/x","Protocol":"SNMPv2c"}`, "", "", NotInList, "Protocol"},
	{`{"Destination":7}`, "", "", TypeError, "Destination"},
	{`{"Destination":"http://h/x","Context":null}`, "", "", TypeError, "Context"},
	{`{"Destination":"http://h/x","Protocol":["Redfish"]}`, "", "", TypeError, "Protocol"},
	{`{"Destination":"http://h/x","Destination":"http://g/x"}`, "", "", Malformed, ""},
	{`[]`, "", "", Malformed, ""},
	{``, "", "", Malformed, ""},
	{`{"Destination":"http://h/x"} {}`, "", "", Malformed, ""},
	{`{"Destination":"http://h/x","Pad":"` + strings.Repeat("x", maxSubscribe) + `"}`, "", "", Malformed, ""},
}

func TestSubscribed(t *testing.T) {
	for _, c := range subscriptionBodies {
		dest, ctx, v, prop := subscribed([]byte(c.body))
		if dest != c.dest || ctx != c.ctx || v != c.v || prop != c.prop {
			t.Errorf("%.80s read as %q %q %v %q, want %q %q %v %q", c.body, dest, ctx, v, prop, c.dest, c.ctx, c.v, c.prop)
		}
	}
}

// FuzzSubscribed holds the subscription body reader to its bounds: what it takes is an http or https URL with a host,
// within its bound, and a context within its, and what it refuses names one of the three properties, or none.
func FuzzSubscribed(f *testing.F) {
	for _, c := range subscriptionBodies {
		f.Add([]byte(c.body))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		dest, ctx, v, prop := subscribed(body)
		if v != Passed {
			if dest != "" || ctx != "" || !slices.Contains([]string{"", "Destination", "Protocol", "Context"}, prop) {
				t.Fatalf("a refusal handed back %q %q naming %q", dest, ctx, prop)
			}
			return
		}
		u, err := url.Parse(dest)
		if err != nil || len(body) > maxSubscribe || len(dest) > maxDestination || len(ctx) > maxContext ||
			u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			t.Fatalf("took a destination of %d bytes and a context of %d", len(dest), len(ctx))
		}
	})
}
