// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller/update"
)

// The images the operator says set one part's firmware, and a bundle's whole combination, of the stepped machine, whose
// steps take b1 to b2 and b2 to b3.
const (
	imageBIOS = "tyto-synthetic-image-bios"
	imageBMC  = "tyto-synthetic-image-bmc"
	hostReset = "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset"
)

// stepsAsked are the bundles a node asked its roost for, past the first, in order.
type stepsAsked struct {
	mu sync.Mutex
	to []string
}

func (a *stepsAsked) through(to leveller) leveller {
	return func(bundle string) (*admission.Resolved, error) {
		a.mu.Lock()
		a.to = append(a.to, bundle)
		a.mu.Unlock()
		return to(bundle)
	}
}

func (a *stepsAsked) bundles() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.to)
}

// steppedNode serves the stepped machine on b1, and what it is asked to move to.
func steppedNode(t *testing.T) (*replay, *stepsAsked) {
	t.Helper()
	var asked stepsAsked
	return levelledOf(t, machines.Named(t, "stepped"), asked.through), &asked
}

// expects tells the node that image sets versions, by firmware key.
func expects(t *testing.T, r *replay, image string, sets string) {
	t.Helper()
	adminWant(t, r.n, 200, "POST", "/admin/v1/update/expect", fmt.Sprintf(`{"sha256":"%x","sets":%s}`, sumOf(image), sets))
}

// realise resets the host and then the BMC, which makes active every image staged for either.
func realise(t *testing.T, r *replay) {
	t.Helper()
	if got := r.Fetch(t, "POST", hostReset, `{"ResetType":"ForceRestart"}`); got.Status/100 != 2 {
		t.Fatalf("ForceRestart = %d %.200s", got.Status, got.Body)
	}
	r.clk.Advance(10 * time.Minute)
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	r.clk.Advance(10 * time.Minute)
}

func TestFirmwareStepsNode(t *testing.T) {
	t.Parallel()
	const bundleL2 = `"IMG-ALPHA-STD-L2.bin"`
	t.Run("T-MODEL-451", func(t *testing.T) {
		r, asked := steppedNode(t)
		expects(t, r, imageBIOS, `{"bios.fw":"3.1"}`)
		expects(t, r, imageBMC, `{"bmc.image":`+bundleL2+`}`)
		for _, image := range []string{imageBIOS, imageBMC} {
			if got := pushImage(t, r, image); got.Status != 202 {
				t.Fatalf("push of %s = %d %.200s, want it taken: each leaves the machine on the way to b2", image, got.Status,
					got.Body)
			}
		}
		for i, run := range updatesOf(t, r).Runs {
			if run.State != update.RunCompleted || run.By != "" {
				t.Errorf("run %d is %s by %q, want completed and by none", i, run.State, run.By)
			}
		}
		if got := asked.bundles(); len(got) != 0 {
			t.Fatalf("the node moved to %v before anything was realised", got)
		}
		realise(t, r)
		if got := asked.bundles(); !slices.Equal(got, []string{"b2"}) {
			t.Errorf("the node moved to %v once both images were active, want b2 alone", got)
		}
	})
	t.Run("T-MODEL-455", func(t *testing.T) {
		r, asked := steppedNode(t)
		expects(t, r, imageNone, `{"bmc.image":"IMG-ALPHA-STD-L3.bin","bios.fw":"3.2"}`)
		if got := pushImage(t, r, imageNone); got.Status != 409 {
			t.Fatalf("push of an image that skips to b3 = %d %.200s, want the steps' refusal, 409", got.Status, got.Body)
		}
		run := updatesOf(t, r).Runs[0]
		if run.State != update.RunRefused || run.By != "steps" || len(run.Sets) != 0 {
			t.Errorf("the run is %s by %q setting %v, want refused by steps and no version", run.State, run.By, run.Sets)
		}
		if c := updateCounts(t, r); c == nil || c.Refused != 1 {
			t.Errorf("status counts %+v, want one refused", c)
		}
		realise(t, r)
		if got := asked.bundles(); len(got) != 0 {
			t.Fatalf("the node moved to %v after a refused update, want it left at b1", got)
		}
		if got := pushImage(t, r, imageGood); got.Status != 202 {
			t.Fatalf("push of b2's image after the refusal = %d %.200s, want it taken", got.Status, got.Body)
		}
		realise(t, r)
		if got := asked.bundles(); !slices.Equal(got, []string{"b2"}) {
			t.Fatalf("the node moved to %v, want b2", got)
		}
		if got := pushImage(t, r, imageNone); got.Status != 202 {
			t.Errorf("push of b3's image from b2 = %d %.200s, want it taken: it is judged from where the node is now", got.Status,
				got.Body)
		}
		t.Run("a machine off every bundle is judged from the bundle the node serves", func(t *testing.T) {
			r, asked := steppedNode(t)
			expects(t, r, imageBIOS, `{"bios.fw":"3.1"}`)
			if got := pushImage(t, r, imageBIOS); got.Status != 202 {
				t.Fatalf("push of b2's BIOS = %d %.200s, want it taken", got.Status, got.Body)
			}
			realise(t, r)
			if got := asked.bundles(); len(got) != 0 {
				t.Fatalf("the node moved to %v, want it left at b1: b2's BIOS with b1's image is no bundle", got)
			}
			if got := pushImage(t, r, imageGood); got.Status != 202 {
				t.Errorf("push of b2's image = %d %.200s, want it taken: b2 follows b1", got.Status, got.Body)
			}
		})
		t.Run("an update is judged from the bundle the machine holds before the node has moved to it", func(t *testing.T) {
			held := make(chan struct{}) // the node's move, which cuts the connections under way
			r := levelledOf(t, machines.Named(t, "stepped"), func(to leveller) leveller {
				return func(bundle string) (*admission.Resolved, error) {
					<-held
					return to(bundle)
				}
			})
			t.Cleanup(func() { close(held) })
			expects(t, r, imageBMC, `{"bmc.image":"IMG-ALPHA-STD-L1.bin","bios.fw":"3.0"}`)
			expects(t, r, imageNone, `{"bmc.image":"IMG-ALPHA-STD-L3.bin","bios.fw":"3.2"}`)
			if got := pushImage(t, r, imageGood); got.Status != 202 {
				t.Fatalf("push of b2's image = %d %.200s, want it taken", got.Status, got.Body)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			r.clk.Advance(10 * time.Minute)
			if got := r.Fetch(t, "POST", hostReset, `{"ResetType":"ForceRestart"}`); got.Status/100 != 2 {
				t.Fatalf("ForceRestart = %d %.200s", got.Status, got.Body)
			}
			r.clk.Advance(10 * time.Minute) // the BIOS lands, and the node would move to b2
			if got := pushImage(t, r, imageBMC); got.Status != 409 {
				t.Errorf("push of b1's image once the machine holds b2 = %d %.200s, want the steps' refusal", got.Status,
					got.Body)
			}
			if got := pushImage(t, r, imageNone); got.Status != 202 {
				t.Errorf("push of b3's image once the machine holds b2 = %d %.200s, want it taken", got.Status, got.Body)
			}
		})
	})
}
