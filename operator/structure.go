// SPDX-License-Identifier: BSD-3-Clause

package operator

import "github.com/sineferro/tyto/nodeapi/bodies"

// MachineStructure is what the node's machine is made of, and its state at one instant, as MachineState has it. Seed is the
// node's, as status reports it, which MachineChanges has too.
type MachineStructure struct {
	bodies.MachineState
	Seed      string    `json:"seed"`
	Structure Structure `json:"structure"`
}

// Structure is the physical machine as its platform describes it, the same for every machine of the kind: no firmware, choice,
// fault, act or number of one unit changes it. Every list is in the order of its names.
type Structure struct {
	Computers   []StructureComputer   `json:"computers"`
	Controllers []StructureController `json:"controllers"`
	Components  []StructureComponent  `json:"components"`
	Links       []StructureLink       `json:"links"`
	Power       []StructureSource     `json:"power"`
	Signals     []StructureSignal     `json:"signals"`
}

// StructureComputer is a computer of the machine.
type StructureComputer struct {
	Computer string `json:"computer"`
}

// StructureController is a controller, the part that it is where the machine has it as one, the computer whose power it is wired
// to, and for one that clients reach through another controller, that one.
type StructureController struct {
	Controller string `json:"controller"`
	Component  string `json:"component,omitempty"`
	Computer   string `json:"computer,omitempty"`
	From       string `json:"from,omitempty"`
}

// StructureComponent is a part. Board is the part that carries it, and Parent the computer or the part whose events reach it,
// none for a part that follows the whole machine. Firmware are the kinds of firmware that it runs.
type StructureComponent struct {
	Component string            `json:"component"`
	Kind      string            `json:"kind"`
	Class     string            `json:"class,omitempty"`
	Board     string            `json:"board,omitempty"`
	Parent    string            `json:"parent,omitempty"`
	Firmware  []string          `json:"firmware,omitempty"`
	Choices   []StructureChoice `json:"choices,omitempty"`
}

// StructureChoice is a choice of a part and its values, the first the one that it starts at.
type StructureChoice struct {
	Choice string   `json:"choice"`
	Values []string `json:"values"`
}

// StructureLink is the link that a part has to its bus, and its lanes. What is at the other end no platform states: the PCI
// functions of the presentation tell it as far as the host sees it.
type StructureLink struct {
	Component string `json:"component"`
	Width     int    `json:"width"`
}

// StructureSource is a source of power and the parts that it feeds. The operator switches an external one.
type StructureSource struct {
	Source   string   `json:"source"`
	External bool     `json:"external"`
	Feeds    []string `json:"feeds"`
}

// StructureSignal is a signal, and the computer or the part that it is of. An input takes its value from outside the machine.
// Kind is what it is, as a temperature, where the hardware file says so.
type StructureSignal struct {
	Signal string `json:"signal"`
	Owner  string `json:"owner"`
	Kind   string `json:"kind,omitempty"`
	Input  bool   `json:"input,omitempty"`
}

// MachinePresentation is how the machine is shown at the node's bundle: what the operating system of each computer finds with
// every part in and working, and where the controllers show the keys of the machine, of which PresentationDigest is. Beside it
// are the numbers of this machine's hardware and its baseline, at the event Seq, of which no digest tells.
type MachinePresentation struct {
	Life               int             `json:"life"`
	Seq                uint64          `json:"seq"`
	StructureDigest    string          `json:"structureDigest"`
	PresentationDigest string          `json:"presentationDigest"`
	PCI                []PCILayout     `json:"pci"` // of the computers that have a layout
	Redfish            []RedfishPlace  `json:"redfish"`
	IPMI               []IPMISensor    `json:"ipmi"`
	Baseline           MachineBaseline `json:"baseline"`
	Numbers            []MachineNumber `json:"numbers"`
}

// MachineBaseline is what the hardware counts as having started with: whether that is settled, and the parts that are in now and
// came in place of the first ones, in order.
type MachineBaseline struct {
	Frozen   bool     `json:"frozen"`
	Replaced []string `json:"replaced"`
}

// What has a number of the hardware.
const (
	OwnedByPart       = "part"
	OwnedByController = "controller"
	OwnedByComputer   = "computer"
	OwnedByMachine    = "machine"
)

// MachineNumber is a number of the hardware that Numbers has too, once however many resources show it. Keys are those that the
// state has it by, for one of no part only once it was changed. Baseline is the number that the hardware counts as having
// started with, nil where that is not known, and Replaced says that what has the number came in place of the first. One that is
// Waiting is the machine's already, and an emulated controller's from its next start.
type MachineNumber struct {
	Name      string        `json:"name"`
	Owner     string        `json:"owner"`
	OwnerKind string        `json:"ownerKind" enum:"part,controller,computer,machine"`
	Value     string        `json:"value"`
	Baseline  *string       `json:"baseline,omitempty"`
	Replaced  bool          `json:"replaced,omitempty"`
	Waiting   bool          `json:"waiting,omitempty"`
	Keys      []string      `json:"keys"`
	Places    []NumberPlace `json:"places"`
}

// Changed says whether the number is another than that of the baseline.
func (n MachineNumber) Changed() bool { return n.Baseline != nil && *n.Baseline != n.Value }

// NumberPlace is a property that shows a number, and the name by which Numbers has it there, "" where it has none.
type NumberPlace struct {
	Path    string `json:"path"`
	Pointer string `json:"pointer"`
	Name    string `json:"name,omitempty"`
}

// PCILayout is the PCI functions of a computer, by address.
type PCILayout struct {
	Computer  string        `json:"computer"`
	Functions []PCIFunction `json:"functions"`
}

// PCIFunction is a PCI function, and the part that it is of where that is known. Parent is the bridge that it is behind, and
// Root the root bus that it is below, which one with a parent has by that; no listing told either of one with neither. Bus is
// the bus on the far side of a bridge, and Behind are the functions whose parent it is.
type PCIFunction struct {
	Address   string   `json:"address"`
	Component string   `json:"component,omitempty"`
	Parent    string   `json:"parent,omitempty"`
	Root      string   `json:"root,omitempty"`
	Bus       string   `json:"bus,omitempty"`
	Class     string   `json:"class"`
	ID        string   `json:"id"`
	Behind    []string `json:"behind,omitempty"`
}

// RedfishPlace is a property that shows a key of the machine. One that shows several has a row for each. Owner is the computer
// or the part that the key is of, or "node", and none for a key of none that is known.
type RedfishPlace struct {
	Controller string `json:"controller"`
	Path       string `json:"path"`
	Pointer    string `json:"pointer"`
	Key        string `json:"key"`
	Owner      string `json:"owner,omitempty"`
}

// IPMISensor is a sensor that reads a key of the machine, with a row for each as a RedfishPlace has.
type IPMISensor struct {
	Controller string `json:"controller"`
	Sensor     int    `json:"sensor"`
	LUN        int    `json:"lun,omitempty"`
	Name       string `json:"name,omitempty"`
	Key        string `json:"key"`
	Owner      string `json:"owner,omitempty"`
}

func (s Structure) present() Structure {
	return Structure{some(s.Computers), some(s.Controllers), some(s.Components), some(s.Links), some(s.Power), some(s.Signals)}
}
