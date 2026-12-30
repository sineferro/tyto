// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/libhootl/files/jsondoc"
	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
)

const (
	root    = "/redfish/v1"
	systems = root + "/Systems"
	chassis = root + "/Chassis"
)

// Own is a number that goes with a controller: what the resource at Path shows of Name, Text that of the baseline and Now the
// present one. Began says that Text tells one controller from another, as no placeholder and no model's number does, and Tells
// that either text does.
type Own struct {
	Path, Name, Text, Now string
	Key                   statekey.Key
	Began, Tells          bool
}

// OwnNumbers are the numbers that the controller id brings with it, in the order of their paths and names: those that the
// resource of its manager and those below it show, and the service root of the BMC, and that no part has. One that a system or a
// chassis shows too is the board's, but that a chassis may show the address of a controller in it.
func (mo *Model) OwnNumbers(id answerer.ID) []Own {
	out, now := slices.Clone(mo.owned()[id]), mo.Machine.Compared()
	for i := range out {
		o := &out[i]
		x := mo.Numbered(o.Path)[o.Name]
		captured := mo.captured(o.Path, x.Pointer)[x.Pointer]
		o.Text, o.Now = mo.began(now, o.Path, x), captured
		if v, held := now.Value(o.Key); held {
			o.Now = strings.Trim(v.Text, " ")
		}
		// What the capture shows alone may look like a number, but what the operator gave in its place is one.
		tells := func(text string) bool {
			return (text != captured || !mo.numbers().alone[o.Key]) && tells(o.Key, text)
		}
		o.Began = tells(o.Text)
		o.Tells = o.Began || tells(o.Now)
	}
	return out
}

// tells says whether text at k tells one piece of hardware from another.
func tells(k statekey.Key, text string) bool {
	switch machine.KindOf(k) {
	case statekey.PartNumberKind:
		return false
	case statekey.SerialKind:
		return text != "" && !placeholder(text)
	}
	return identity.Digits(machine.Bare(k, text)) != ""
}

// Owns says whether the controller id brings the number at k with it.
func (mo *Model) Owns(id answerer.ID, k statekey.Key) bool {
	return slices.ContainsFunc(mo.owned()[id], func(o Own) bool { return o.Key == k })
}

// owned are the own numbers of each controller, without their texts. The capture alone tells them, so they are found once.
func (mo *Model) owned() map[answerer.ID][]Own {
	mo.ownOnce.Do(func() { mo.own = mo.findOwned() })
	return mo.own
}

func (mo *Model) findOwned() map[answerer.ID][]Own {
	t, at := mo.tree, map[answerer.ID]string{}
	managers := capability.Managers(controller.Opaque(t.Source(answerer.BMC)))
	for _, p := range managers {
		id := t.Owner(p)
		if _, has := at[id]; has {
			continue
		}
		its := slices.DeleteFunc(slices.Clone(managers), func(p string) bool { return t.Owner(p) != id })
		at[id] = cmp.Or(capability.ResetManager(controller.Opaque(t.Source(id)), its), p)
	}
	boards, out := map[statekey.Key]bool{}, map[answerer.ID][]Own{}
	for _, path := range mo.NumberedPaths() {
		named, id := mo.Numbered(path), t.Owner(path)
		manager, manages := at[id]
		for _, name := range slices.Sorted(maps.Keys(named)) {
			x := named[name]
			if below(path, systems) || below(path, chassis) && name != "mac" {
				boards[x.Key] = true
			}
			if x.Of == "" && manages &&
				(below(path, manager) || id == answerer.BMC && strings.TrimSuffix(path, "/") == root) {
				out[id] = append(out[id], Own{Path: path, Name: name, Key: x.Key})
			}
		}
	}
	for id, own := range out {
		out[id] = slices.DeleteFunc(own, func(o Own) bool { return boards[o.Key] })
	}
	return out
}

// Brought is the component that brings the number of each place with it which a controller has of its own, by all the keys that
// the machine may hold it by.
func (mo *Model) Brought() map[statekey.Key]string {
	out := map[statekey.Key]string{}
	for id := range mo.pl.Hardware.Wiring {
		part := fw.Part(&mo.pl.Hardware, id)
		if part == "" {
			continue
		}
		for _, o := range mo.OwnNumbers(answerer.ID(id)) {
			for _, k := range mo.KeysOf(o.Key) {
				out[k] = part
			}
		}
	}
	return out
}

// Began are the texts of the baseline that the numbers of the resources have, by their keys.
func (mo *Model) Began() map[statekey.Key]string {
	out, now := map[statekey.Key]string{}, mo.Machine.Compared()
	for _, path := range mo.NumberedPaths() {
		for _, x := range mo.Numbered(path) {
			out[x.Key] = mo.began(now, path, x)
		}
	}
	return out
}

func (mo *Model) began(at machine.Compared, path string, x Number) string {
	for _, k := range mo.KeysOf(x.Key) {
		// One set up at another bundle may be held by the keys of that alone.
		if text, has := at.BaselineOf(k); has && text != mo.start[k] {
			return strings.Trim(text, " ")
		}
	}
	if text, has := at.BaselineOf(x.Key); has {
		return strings.Trim(text, " ")
	}
	return mo.captured(path, x.Pointer)[x.Pointer]
}

// captured are the texts that the node's capture has at pointers of the resource at path.
func (mo *Model) captured(path string, pointers ...string) map[string]string {
	r, _ := mo.tree.Source(mo.tree.Owner(path)).Captured(path)
	shown, _ := jsondoc.Fields(r.Body, pointers...)
	out := make(map[string]string, len(pointers))
	for _, p := range pointers {
		out[p] = strings.Trim(shown[p].Text, " ")
	}
	return out
}

func below(path, of string) bool {
	return path == of || strings.HasPrefix(path, strings.TrimSuffix(of, "/")+"/")
}
