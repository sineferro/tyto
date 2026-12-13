// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"reflect"
	"strings"
	"testing"
)

func TestLinkCount(t *testing.T) {
	body := `{"@odata.id":"https://bmc.example/a","Members@odata.nextLink":"https://bmc.example/b?$skip=2",` +
		`"Members@odata.navigationLink":"https://bmc.example/c",` +
		`"AVeryLongPropertyNameThatRunsOnAndOn@odata.navigationLink":"http://bmc.example/d",` +
		`"TaskMonitor":"https://bmc.example/e","@odata.nextLink":"/redfish/v1/f",` +
		`"Links":{"x@odata.navigationLink":"/redfish/v1/g","@odata.id":"/redfish/v1/h"},` +
		`"Description":"https://bmc.example/i","@odata.context":"https://bmc.example/j","Odd":"ftp://bmc.example/k",` +
		`"Target":{"@odata.id":"ftp://bmc.example/l"}}`
	for _, piece := range []int{1, 7, len(body)} {
		u := uploadScanner{noTargets: true}
		for b := []byte(body); len(b) > 0; {
			n := min(piece, len(b))
			if _, err := u.Write(b[:n]); err != nil {
				t.Fatal(err)
			}
			b = b[n:]
		}
		if u.abs != 5 {
			t.Errorf("in pieces of %d: %d absolute links counted, want 5", piece, u.abs)
		}
	}
}

func FuzzUploads(f *testing.F) {
	seed := `{"@odata.id":"/redfish/v1/UpdateService","MultipartHttpPushUri":"https://bmc.example/up","HttpPushUri":"/push"}`
	f.Add([]byte(seed), 5)
	f.Add([]byte(`{"HttpPushUri": 7, "x": "\"HttpPushUri\":\"/fake\""}`), 1)
	f.Add([]byte(strings.Repeat(`{"HttpPushUri":"/a"},`, 40)), 9)
	f.Add([]byte(`{"Members@odata.nextLink":"https://b/x","Long`+strings.Repeat("x", 120)+`@odata.navigationLink":"//b/y",`+
		`"TaskMonitor":"http:/b/z","HttpPushUri":"https:\\b\\up"}`), 3)
	f.Fuzz(func(t *testing.T, body []byte, split int) {
		paths := func(n int) []string {
			var u uploadScanner
			fzFeed(t, &u, body, n)
			return u.Paths()
		}
		got := paths(split)
		if string(body) == seed && !reflect.DeepEqual(got, []string{"/up", "/push"}) {
			t.Fatalf("the seed: %q", got)
		}
		if len(got) > MaxUploadURIs {
			t.Fatalf("%d targets learned, the most is %d", len(got), MaxUploadURIs)
		}
		for _, p := range got {
			if !strings.HasPrefix(p, "/") {
				t.Fatalf("learned %q, not a path", p)
			}
		}
		if whole := paths(len(body) + 1); !reflect.DeepEqual(whole, got) {
			t.Fatalf("pieces of %d learned %q, the whole body %q", split, got, whole)
		}
	})
}
