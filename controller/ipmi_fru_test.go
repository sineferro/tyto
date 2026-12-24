// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"fmt"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/machine/machinetest"
)

// changing is a source whose one resource has other texts at every lookup.
type changing struct {
	tree
	looked *int
}

func (s changing) Captured(string) (Resource, bool) {
	*s.looked++
	return Resource{Status: 200, Body: fmt.Appendf(nil, `{"A":"a%[1]d","B":"b%[1]d"}`, *s.looked)}, true
}

// The texts of one resource are those of one moment, in a device and in all that are read together.
func TestDeviceTextsTogether(t *testing.T) {
	clk := clock.NewDriven(time.Unix(0, 0))
	sources := map[string]TextSource{"/A": {Place: Place{boundsPath, "/A"}}, "/B": {Place: Place{boundsPath, "/B"}}}
	image := func(read func(string) string) []byte { return []byte(read("/A")[1:] + " " + read("/B")[1:]) }
	s, err := New(changing{looked: new(int)}, testErrs, machinetest.New(clk, nil), clk,
		WithSessions(Sessions{Seed: []byte("fru"), Profile: logRules}),
		WithIPMI(IPMISettings{Devices: []Device{{ID: 1, Image: image, Sources: sources},
			{ID: 2, Image: image, Sources: sources}}}))
	if err != nil {
		t.Fatal(err)
	}
	var first, second int
	i := s.IPMITable(t.Context(), func() error { return nil })
	if _, err := fmt.Sscan(string(i.Device(2)), &first, &second); err != nil || first != second {
		t.Errorf("a device has the texts of lookups %d and %d, %v", first, second, err)
	}
	both := i.Devices()
	if one, other := string(both[1]), string(both[2]); one == "" || one != other {
		t.Errorf("devices read together have the texts of lookups %q and %q", one, other)
	}
}
