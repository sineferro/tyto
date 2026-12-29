// SPDX-License-Identifier: BSD-3-Clause

package graph

import (
	"strings"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

// Schema is what can be asked, in the language of GraphQL. The types of this package are held to it.
func Schema() string {
	return strings.NewReplacer("{validity}", "`"+strings.Join([]string{string(machine.Unpowered), string(machine.Absent),
		string(machine.Failed), string(machine.NotSampled), operator.Withheld}, "`, `")+"`").Replace(schema)
}

const schema = `schema {
  query: Query
}

"""
One node of tyto. It can be asked and not changed.
"""
type Query {
  "The machine that the node simulates."
  machine: Machine!
}

"""
A simulated machine: what it is made of, its state, and how its controllers and operating systems show it. The words are those of
the calls 'machine/structure', 'machine' and 'machine/presentation'. Every field that leads to another part has one there that
leads back. What is not known, or is not there, is null.
"""
type Machine {
  "The digest of what the machine is made of, the same for every machine of the kind."
  structureDigest: String!
  "The digest of how the machine is shown."
  presentationDigest: String!
  "Every computer, by name."
  computers: [Computer!]!
  "The computer of a name, null for none. So are all that take a name."
  computer(name: String!): Computer
  "Every controller, by name."
  controllers: [Controller!]!
  controller(name: String!): Controller
  "Every part, by name, or those of one kind."
  components(kind: String): [Component!]!
  component(name: String!): Component
  "Every link that a part has to its bus, by the name of the part."
  links: [Link!]!
  "Every source of power, by name."
  power: [Source!]!
  source(name: String!): Source
  "Every signal, by name, or those of one kind, such as 'temperature'."
  signals(kind: String): [Signal!]!
  signal(name: String!): Signal
  "Every PCI function that an operating system finds with every part in and working, by computer and address."
  functions: [PCIFunction!]!
  "Every property that shows a key, or those of one resource by its path, or those of some keys."
  redfish(path: String, keys: [String!]): [RedfishPlace!]!
  "Every sensor that reads a key, or those of some keys."
  ipmi(keys: [String!]): [IPMISensor!]!
  "Every number of the hardware that 'machine-identity' can change, or those alone that are not as at first, or that are."
  numbers(changed: Boolean): [HardwareNumber!]!
  "The number of 'numbers' that has a key. A replaced BMC's has 'q:bmc.serial' if a place is bound to that, else its place's."
  number(key: String!): HardwareNumber
  "Whether the baseline is settled, by the first boot or by 'machine-baseline'. Before that a number that is given is part of it."
  baselineFrozen: Boolean!
  "Every key, or those asked for that the machine holds, in the order asked."
  state(keys: [String!]): [StateValue!]!
}

"""
What a key, a signal or a number is of: the machine itself for a key of the whole node, as 'node.power'. Only a number is a
controller's.
"""
union Owner = Computer | Component | Controller | Machine

"A computer of the machine."
type Computer {
  "Its name."
  computer: String!
  "The controllers that are wired to its power."
  controllers: [Controller!]!
  "The parts that its events reach."
  children: [Component!]!
  "The signals that are its own, not those of its parts."
  signals: [Signal!]!
  "The numbers that its system shows and that no part has."
  numbers: [HardwareNumber!]!
  "The PCI functions that its operating system finds."
  functions: [PCIFunction!]!
  "Where its keys are shown over Redfish."
  redfish: [RedfishPlace!]!
  "The sensors of IPMI that read its keys."
  ipmi: [IPMISensor!]!
  "Its keys, or those of them that are asked for."
  state(keys: [String!]): [StateValue!]!
}

"A controller."
type Controller {
  "Its name."
  controller: String!
  "The part that it is, whose state tells whether it is out. Null where the hardware file has none for it."
  component: Component
  "The numbers that it brings with it, as its own MAC addresses."
  numbers: [HardwareNumber!]!
  "The computer whose power it is wired to."
  computer: Computer
  "The controller through which clients reach it, null for one that they reach by itself."
  from: Controller
  "The controllers that clients reach through it."
  relays: [Controller!]!
  "What it shows over Redfish. One that runs from its own firmware image shows what only that knows, and has nothing here."
  redfish: [RedfishPlace!]!
  "What it shows over IPMI, the same."
  ipmi: [IPMISensor!]!
}

"A part of the machine. One that is out is still here, and its state tells it."
type Component {
  "Its name."
  component: String!
  kind: String!
  class: String
  "The part that carries it."
  board: Component
  "The parts that it carries."
  carries: [Component!]!
  "The computer or the part whose events reach it, null for a part that follows the whole machine."
  parent: Owner
  "The parts that its events reach."
  children: [Component!]!
  "The controllers that it is, none for most."
  controllers: [Controller!]!
  "Whether it came in place of the first one."
  replaced: Boolean!
  "The numbers that are its own. Those of a controller are at the controller."
  numbers: [HardwareNumber!]!
  "The kinds of firmware that it runs. Their versions are in its state."
  firmware: [String!]!
  "What can be chosen of it. What is chosen is in its state."
  choices: [Choice!]!
  "The link that it has to its bus."
  link: Link
  "The sources of power that feed it."
  fedBy: [Source!]!
  signals: [Signal!]!
  "The PCI functions that are known to be of it."
  functions: [PCIFunction!]!
  "Where its keys are shown over Redfish."
  redfish: [RedfishPlace!]!
  "The sensors of IPMI that read its keys."
  ipmi: [IPMISensor!]!
  "Its keys, or those of them that are asked for."
  state(keys: [String!]): [StateValue!]!
}

"A choice of a part."
type Choice {
  "Its name."
  choice: String!
  "What it can be, the first what it starts at."
  values: [String!]!
  component: Component!
}

"The link that a part has to its bus."
type Link {
  component: Component!
  "Its lanes with nothing wrong. How many it has now is at '<component>.link-width' in the state."
  width: Int!
}

"A source of power."
type Source {
  "Its name."
  source: String!
  "Whether it comes from outside the machine, so that the operator switches it."
  external: Boolean!
  "The parts that it feeds."
  feeds: [Component!]!
}

"A signal."
type Signal {
  "Its name, such as 'gpu1.temp0'. Its key is that with 'q:' before it."
  signal: String!
  "What it is, such as 'temperature', where the hardware file says so."
  kind: String
  "Whether it takes its value from outside the machine."
  input: Boolean!
  owner: Owner
  "Its key, and that of the value it was given from outside, if any."
  state: [StateValue!]!
  "Where it is shown over Redfish."
  redfish: [RedfishPlace!]!
  "The sensors of IPMI that read it."
  ipmi: [IPMISensor!]!
}

"A PCI function, as an operating system finds it with every part in and working."
type PCIFunction {
  address: String!
  "The computer whose operating system finds it."
  computer: Computer!
  "The part that it is of."
  component: Component
  "The bridge that it is behind."
  parent: PCIFunction
  "The root bus that it is below. One with a parent has it by that, and has none here."
  root: String
  "The bus on the far side of a bridge."
  bus: String
  class: String!
  id: String!
  "The functions whose parent it is."
  behind: [PCIFunction!]!
}

"A key of the machine and its value."
type StateValue {
  key: String!
  "Its value, null where it cannot be read."
  value: String
  "Why it cannot be read: {validity}. Null where it can."
  validity: String
  "What it is of, null where that is not known."
  owner: Owner
  "The signal that it is of."
  signal: Signal
  "The number of the hardware that it is."
  number: HardwareNumber
  "Where it is shown over Redfish."
  redfish: [RedfishPlace!]!
  "The sensors of IPMI that read it."
  ipmi: [IPMISensor!]!
}

"A property that shows a key. One that shows several is here once for each."
type RedfishPlace {
  controller: Controller!
  "The path of the resource."
  path: String!
  "The place in it, as a JSON pointer."
  pointer: String!
  key: String!
  "What the key is of, null where that is not known."
  owner: Owner
  "The signal that the key is of."
  signal: Signal
  "The key as it is now, null where the machine does not hold it, as a fault that is not there."
  state: StateValue
}

"A sensor of IPMI that reads a key. One that reads several is here once for each."
type IPMISensor {
  controller: Controller!
  "Its number."
  sensor: Int!
  "The logical unit that it is at."
  lun: Int!
  name: String
  key: String!
  "What the key is of, null where that is not known."
  owner: Owner
  "The signal that the key is of."
  signal: Signal
  "The key as it is now, null where the machine does not hold it, as a fault that is not there."
  state: StateValue
}

"A number of the hardware, such as a serial number or a MAC address, once however many places show it."
type HardwareNumber {
  "What it is, as 'serial', 'uuid', 'mac' or, of a port of a part, 'mac.P1'."
  name: String!
  "The number that the machine has now, whatever a client wrote over it at one of its places."
  value: String!
  "The number that the hardware counts as having started with, null where that is not known."
  baseline: String
  "Whether the part or the controller that has it came in place of the first one."
  replaced: Boolean!
  "Whether a controller that runs from its own firmware image has it only from its next start. The machine has it already."
  waiting: Boolean!
  "The part, else the controller that brings it, else the computer whose system shows it, else the machine."
  owner: Owner!
  "The keys that the state has it by, for one that is no part's once it was changed."
  keys: [String!]!
  "Those of them that the machine holds."
  state: [StateValue!]!
  "Where Redfish shows it."
  places: [NumberPlace!]!
}

"A property of Redfish that shows a number. Without a row of the platform it shows what was captured until the number changes."
type NumberPlace {
  "The path of the resource."
  path: String!
  "The place in it, as a JSON pointer."
  pointer: String!
  "The name that 'machine-identity' has for the number at this resource, null for none."
  name: String
  number: HardwareNumber!
}
`
