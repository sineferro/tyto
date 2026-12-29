// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"errors"
	"maps"
	"slices"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
)

var errShownTwice = errors.New("node: the binding writes a resource the staged settings show")

// writes are the write path of the BMC, which own is the capture of: the family's forms, its systems' resets, and the classes
// and code of the capabilities its set names, or fail-closed classes where it names none.
func (c *Composition) writes(own controller.Recorded) (controller.Option, error) {
	mo, sys := c.mo, c.mo.System()
	manager := capability.ManagerOf(own, sys)
	if sys == "" { // as in a power shelf, which has no system to say what manages it
		manager = capability.ResetManager(own, c.managers)
	}
	w := controller.Writes{Properties: maps.Clone(mo.classes), Systems: mo.systems,
		Forms: c.p.Writes, Manager: manager}
	var post []string
	for _, s := range mo.Host.Post {
		post = append(post, s.State)
	}
	set, err := c.capabilities(answerer.BMC, capability.Context{Source: controller.Opaque(own), System: sys,
		Computer: mo.Computer, Post: post, Complete: mo.Host.Complete, Systems: mo.systems})
	if set == nil || err != nil {
		return controller.WithWrites(w), err
	}
	// The staged settings show the live values from the machine; a row there would show them again in the binding's
	// own encoding.
	live := set.Live()
	if live != "" && slices.ContainsFunc(mo.Binding.Rows, func(r quantity.Row) bool { return r.Path == live }) {
		return nil, modelRefused(stepShown, errShownTwice)
	}
	c.sourced = append(c.sourced, set.Sourced()...)
	c.PostCodes = set.PostCodes()
	return controller.WithWrites(set.Writes(w)), nil
}

// relayWrites is the write path of the relayed controller id over its capture src: the classes and code of the capabilities
// its set names, in the BMC's family's forms; none where it names none, when its writes keep the replay's refusal.
func (c *Composition) relayWrites(id answerer.ID, src controller.Recorded) ([]controller.Option, error) {
	set, err := c.capabilities(id, capability.Context{Source: controller.Opaque(src)})
	if set == nil || err != nil {
		return nil, err
	}
	rows := set.Sourced()
	for i := range rows {
		rows[i].Controller = string(id)
	}
	c.sourced = append(c.sourced, rows...)
	return []controller.Option{controller.WithWrites(set.Writes(controller.Writes{Forms: c.p.Writes}))}, nil
}

// capabilities are the capabilities the set of controller id names, built over ctx with what it holds for each; nil where it
// names none. What it judges a firmware update by is the same for each controller: the hardware, the images, the node's
// ledger, and the platform's firmware steps over its bundles from the one the node is at.
func (c *Composition) capabilities(id answerer.ID, ctx capability.Context) (*capability.Set, error) {
	mo := c.mo
	s := mo.pl.Sets[string(id)]
	if s == nil || s.Capabilities.On() == nil {
		return nil, nil
	}
	ctx.ID, ctx.Paths = string(id), c.t.Held(id)
	if st := s.Capabilities.StagedSettings; st != nil {
		ctx.Enumerations = st.Enumerations
	}
	ctx.Hardware, ctx.Images, ctx.Ledger = &mo.pl.Hardware, mo.pl.Images.Entries, mo.ledger
	ctx.Steps, ctx.Bundles, ctx.Bundle = mo.pl.Steps, mo.pl.Bundles, mo.bundle
	ctx.Attesting = &mo.Attesting
	set, err := capability.New(ctx, s.Capabilities)
	if err != nil {
		return nil, modelRefused(stepCapabilities, err)
	}
	for _, text := range set.Remarks() {
		if r := (Remark{Controller: string(id), Text: text}); !slices.Contains(c.Remarks, r) {
			c.Remarks = append(c.Remarks, r)
		}
	}
	return set, nil
}
