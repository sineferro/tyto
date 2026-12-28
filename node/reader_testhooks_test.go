// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
)

// A machine holds a password as it was set, and the address of an image as it was given, and the operator API tells its state
// in four calls and in the changes. A token that may only read is told the rest of it.
func TestReaderOfAMachine(t *testing.T) {
	t.Parallel()
	const reader, password, image = "a-token-that-may-only-read", "MARKED-password", "http://user:MARKED-too@192.0.2.9/a.iso"
	cfg := questionedRig(t)
	cfg.Readers = []string{reader}
	n := modelServed(t, cfg).n
	for _, act := range []machine.Act{
		machine.Stage{Computer: "host", Settings: map[string]string{"AdminPassword": `"` + password + `"`}},
		machine.Stage{Computer: "host", Settings: map[string]string{"UserPassword": `"` + password + `"`}, Now: true},
		machine.Media{Computer: "host", Slot: "cd", Image: image},
	} {
		from := machine.Source{Kind: machine.Controller, ID: "bmc"}
		if got := n.Machine().Do(machine.Command{From: from, Act: act}); got.Outcome != machine.Applied {
			t.Fatalf("%T is %v, want it applied", act, got)
		}
	}
	seed := machineMade(t, n).Seed
	for _, c := range [][3]string{{"GET", "status"}, {"GET", "machine"}, {"GET", "machine/changes"}, {"GET", "machine/structure"},
		{"GET", "machine/presentation"}, {"GET", "machine/identity"},
		{"POST", "graphql", questionBody(t, `{machine {state {key value validity} computers {state {key value}}}}`)}} {
		req, err := http.NewRequest(c[0], "http://"+n.AdminAddr().String()+"/admin/v1/"+c[1], strings.NewReader(c[2]))
		testkit.Must(t, err)
		req.Header.Set("Authorization", "Bearer "+reader)
		resp, err := http.DefaultClient.Do(req)
		testkit.Must(t, err)
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		testkit.Must(t, err)
		if resp.StatusCode != 200 || strings.Contains(string(b), "MARKED") || strings.Contains(string(b), seed) {
			t.Errorf("%s = %d for a reader and tells a password %t, the seed %t; want 200 and neither", c[1], resp.StatusCode,
				strings.Contains(string(b), "MARKED"), strings.Contains(string(b), seed))
		}
		tells := c[1] == "machine" || c[1] == "machine/changes" || c[1] == "machine/structure" || c[1] == "graphql"
		if all := adminWant(t, n, 200, c[0], "/admin/v1/"+c[1], c[2]); strings.Contains(all, password) != tells ||
			strings.Contains(all, image) != tells {
			t.Errorf("%s tells the admin the password %t and the image %t, want %t", c[1], strings.Contains(all, password),
				strings.Contains(all, image), tells)
		}
	}
}
