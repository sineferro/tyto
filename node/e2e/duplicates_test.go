// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

const (
	firstCard  = "/redfish/v1/Chassis/1/PCIeDevices/Card1"
	secondCard = "/redfish/v1/Chassis/1/PCIeDevices/Card2"
)

// shownAs is a member's Name and Id.
type shownAs struct{ Name, ID string }

// memberAs is the body r serves at path, read as JSON, and the identity it shows.
func memberAs(t *testing.T, r *replay, path string) (map[string]any, shownAs) {
	t.Helper()
	got := r.fetch(t, "GET", path)
	var body map[string]any
	if got.Status != 200 || json.Unmarshal(got.Body, &body) != nil {
		t.Fatalf("GET %s = %d %.200s, want a JSON body", path, got.Status, got.Body)
	}
	name, _ := body["Name"].(string)
	id, _ := body["Id"].(string)
	return body, shownAs{name, id}
}

// repeats are the identities two members or more show, over the members every collection r serves lists, and how many
// show each.
func repeats(t *testing.T, r *replay) map[shownAs]int {
	t.Helper()
	count := map[shownAs]int{}
	for _, res := range r.n.Resources() {
		var list struct {
			Members []struct {
				ID string `json:"@odata.id"`
			}
		}
		if json.Unmarshal(res.Body, &list) != nil || list.Members == nil {
			continue
		}
		got := r.fetch(t, "GET", res.Path)
		testkit.Must(t, json.Unmarshal(got.Body, &list))
		for _, m := range list.Members {
			_, who := memberAs(t, r, m.ID)
			count[who]++
		}
	}
	maps.DeleteFunc(count, func(_ shownAs, n int) bool { return n < 2 })
	return count
}

// memberActs are the acts that change a riser's members: a card pulled and put back, the riser that carries the cards
// pulled and put back, and the accelerator pulled, put back and replaced.
var memberActs = [][2]string{
	{"remove", `{"component":"card2"}`}, {"reseat", `{"component":"card2"}`},
	{"remove", `{"component":"riser"}`}, {"reseat", `{"component":"riser"}`},
	{"remove", `{"component":"accel1"}`}, {"reseat", `{"component":"accel1"}`},
	{"replace", `{"component":"accel1","serial":"SYN-ACC-0002"}`},
}

// A duplicate Name and Id is a fault an operator makes with pins, which change nothing else and are listed as run
// validity, and no act on the machine makes one; one the capture holds is served as captured through every act. A pair
// valid as JSON needs no declaration: what strict JSON refuses is a defect, and two members sharing a Name and an Id are
// not that.
func TestDuplicateNameAndID(t *testing.T) {
	t.Parallel()
	t.Run("T-FAULT-005", func(t *testing.T) {
		t.Run("pinned, two members show one identity and nothing else changes; cleared, each shows its own", func(t *testing.T) {
			r := firstModelled(t, machines.Named(t, "riser"))
			if got := repeats(t, r); len(got) != 0 {
				t.Fatalf("the capture shows %v twice, want no duplicate to start from", got)
			}
			first, one := memberAs(t, r, firstCard)
			second, two := memberAs(t, r, secondCard)
			list := r.fetch(t, "GET", "/redfish/v1/Chassis/1/PCIeDevices").Body
			pin := func(act, pointer, value string) {
				body := `{"controller":"bmc","path":"` + secondCard + `","pointer":"` + pointer + `"`
				if value != "" {
					body += `,"value":` + value
				}
				adminWant(t, r.n, 204, "POST", "/admin/v1/pins/"+act, body+"}")
			}
			pin("set", "/Name", jsonString(one.Name))
			pin("set", "/Id", jsonString(one.ID))
			pinned, who := memberAs(t, r, secondCard)
			if who != one {
				t.Errorf("pinned, the second member shows %+v, want %+v", who, one)
			}
			pinned["Name"], pinned["Id"] = second["Name"], second["Id"]
			if again, _ := memberAs(t, r, firstCard); !reflect.DeepEqual(pinned, second) || !reflect.DeepEqual(again, first) {
				t.Errorf("pinned, the members show %v and %v beyond the pins, want %v and %v", again, pinned, first, second)
			}
			if got := r.fetch(t, "GET", "/redfish/v1/Chassis/1/PCIeDevices").Body; string(got) != string(list) {
				t.Errorf("pinned, the collection shows %s, want %s", got, list)
			}
			var pins []string
			for _, p := range r.n.Validity().Pins {
				pins = append(pins, p.Controller+" "+p.Path+"#"+p.Pointer)
			}
			if want := []string{"bmc " + secondCard + "#/Name", "bmc " + secondCard + "#/Id"}; !slices.Equal(pins, want) {
				t.Errorf("run validity lists the pins %q, want %q", pins, want)
			}
			pin("clear", "/Name", "")
			pin("clear", "/Id", "")
			if cleared, who := memberAs(t, r, secondCard); who != two || !reflect.DeepEqual(cleared, second) {
				t.Errorf("cleared, the second member shows %v, want %v", cleared, second)
			}
			if got := r.n.Validity().Pins; len(got) != 0 {
				t.Errorf("cleared, run validity lists the pins %v", got)
			}
			for _, a := range memberActs {
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/"+a[0], a[1])
				if got := repeats(t, r); len(got) != 0 {
					t.Errorf("after %s %s the members show %v twice or more, which the capture does not", a[0], a[1], got)
				}
			}
		})
		t.Run("a pair the capture holds is served as captured through every act", func(t *testing.T) {
			ms, err := machines.Of(machines.Crafted(t, machines.Replace("machines/riser.yaml", "body: {Name: Card 2,",
				"body: {Name: Card 1, Id: Card1,")))
			testkit.Must(t, err)
			i := slices.IndexFunc(ms, func(m *machines.M) bool { return m.Name == "riser" })
			r := firstModelled(t, ms[i])
			pair := map[shownAs]int{{"Card 1", "Card1"}: 2}
			if got := repeats(t, r); !maps.Equal(got, pair) {
				t.Fatalf("served from the capture, the members show %v twice or more, want %v", got, pair)
			}
			for _, a := range memberActs {
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/"+a[0], a[1])
				for _, path := range []string{firstCard, secondCard} {
					if _, who := memberAs(t, r, path); who != (shownAs{"Card 1", "Card1"}) {
						t.Errorf("after %s %s, %s shows %+v, want the captured Card 1 and Card1", a[0], a[1], path, who)
					}
				}
				want := pair
				if a == memberActs[0] || a == memberActs[2] {
					want = map[shownAs]int{} // the second card, or both, unlisted while out
				}
				if got := repeats(t, r); !maps.Equal(got, want) {
					t.Errorf("after %s %s the members show %v twice or more, want %v", a[0], a[1], got, want)
				}
			}
		})
	})
}
