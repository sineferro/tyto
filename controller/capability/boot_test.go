// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
)

// headed is a capture whose every answer has an Allow.
type headed struct {
	controller.Recorded
	allow string
}

func (h headed) Captured(p string) (controller.Resource, bool) {
	res, ok := h.Recorded.Captured(p)
	res.Header = []wire.Header{{Name: "Allow", Value: h.allow}}
	return res, ok
}

// A settings resource that the capture shows to take no order is refused, not served as one that does.
func TestBootOrderSettings(t *testing.T) {
	const at = sysAt + "/Settings"
	with := func(edit func(neutral)) controller.Recorded {
		src := capture()
		src[at] = `{"Name":"Pending"}`
		edit(src)
		return src
	}
	asIs := func(neutral) {}
	for name, c := range map[string]struct {
		src      controller.Recorded
		settings string
		ok       bool
	}{
		"taken where the capture gives no Allow":    {with(asIs), "{system}/Settings", true},
		"taken where the Allow has PATCH":           {headed{with(asIs), "GET, PATCH"}, at, true},
		"refused where the Allow lacks PATCH":       {headed{with(asIs), "GET"}, at, false},
		"refused at a resource the capture lacks":   {with(func(n neutral) { delete(n, at) }), at, false},
		"refused at one the capture does not parse": {with(func(n neutral) { n[at] = `{` }), at, false},
		"refused at the system by its path":         {with(asIs), sysAt, false},
		"refused where the system shows no order": {with(func(n neutral) {
			n[sysAt] = strings.Replace(n[sysAt], `,"BootOrder":["B1","B2"]`, "", 1)
		}), at, false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := over(capture())
			ctx.Source = c.src
			_, err := capability.New(ctx, platform.Capabilities{BootOrder: &platform.BootOrder{Settings: c.settings}})
			if c.ok && err != nil || !c.ok && !errors.Is(err, capability.ErrConfig) {
				t.Errorf("built with %v, want it taken: %v", err, c.ok)
			}
		})
	}
}
