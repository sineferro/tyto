// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"errors"
	"slices"

	"github.com/sineferro/tyto/machine"
)

// ErrWord is a word of the other vocabulary: a surface's form where the machine's word belongs, a machine word
// where the surface's was captured, or a captured word the machine has none for. It quotes none of it.
var ErrWord = errors.New("controller: a word of the wrong vocabulary")

// word is one word of the machine and the form a Redfish surface gives it.
type word struct{ machine, surface string }

// The words the surface spells otherwise than the machine does, by the key they are held at.
var (
	powerWords = []word{{machine.PowerOff, "Off"}, {machine.PoweringOn, "PoweringOn"}, {machine.PowerOn, "On"},
		{machine.PoweringOff, "PoweringOff"}}
	enablementWords = []word{{machine.Once, "Once"}, {machine.Continuous, "Continuous"}, {machine.Disabled, "Disabled"}}
	progressWords   = []word{{machine.BootNone, "None"}}
	healthWords     = []word{{machine.HealthOK, "OK"}, {machine.HealthWarning, "Warning"},
		{machine.HealthCritical, "Critical"}}
)

// wordsAt are the words a key's values are mapped through, nil where the surface spells the machine's text itself:
// a power region but the node's, a boot request's enablement, a boot progress, whose other words pass through, and a
// part's health, shown or kept.
func wordsAt(k machine.Key) []word {
	if k.Class() != machine.RegionKey {
		return nil
	}
	switch {
	case k.Name() == machine.PowerRegion && k.Owner() != machine.Unit:
		return powerWords
	case k.Name() == machine.BootEnabled:
		return enablementWords
	case k.Name() == machine.BootProgress:
		return progressWords
	case k.Name() == machine.HealthRegion || k.Name() == machine.KeptHealth:
		return healthWords
	}
	return nil
}

// Rendered is the text a Redfish surface shows for w, the machine's text at k.
func Rendered(k machine.Key, w string) string {
	if i := slices.IndexFunc(wordsAt(k), func(p word) bool { return p.machine == w }); i >= 0 {
		return wordsAt(k)[i].surface
	}
	return w
}

// MachineWord is the machine's word for literal, a captured surface's text at k. A key with no words of its own holds the
// literal as captured. Where it has, the literal must be the surface's form of one: the machine's own word, and a
// word of no form, are refused, except at a boot progress, where the words of no form pass through.
func MachineWord(k machine.Key, literal string) (string, error) {
	words := wordsAt(k)
	if words == nil {
		return literal, nil
	}
	if i := slices.IndexFunc(words, func(p word) bool { return p.surface == literal }); i >= 0 {
		return words[i].machine, nil
	}
	if k.Name() == machine.BootProgress && !slices.ContainsFunc(words, func(p word) bool { return p.machine == literal }) {
		return literal, nil
	}
	return "", ErrWord
}

// Own checks w is a word a machine may hold at k: no surface's form of one of its words.
func Own(k machine.Key, w string) error {
	if slices.ContainsFunc(wordsAt(k), func(p word) bool { return p.surface == w }) {
		return ErrWord
	}
	return nil
}
