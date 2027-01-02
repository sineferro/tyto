// SPDX-License-Identifier: BSD-3-Clause

package operator

// callTexts are the texts of each call, by its operation id.
var callTexts = map[string]callText{
	// Node.
	"status": {
		group: groupNode, summary: "Read the status of the node",
		text: "Says what the node serves, and what its answers are worth: what was taken from a capture, what is a " +
			"stand-in, what is pinned, and what failed. It has the states of the surfaces, the updates under way, and " +
			"where controllers are out of step with the machine.",
	},
	"requests": {
		group: groupNode, summary: "List the requests that the node answered",
		text: "Lists the requests that clients made of every surface, in the order in which they came. The node " +
			"keeps the last 4096 over Redfish and the last 4096 over IPMI. A request that has had no answer yet is not " +
			"here.",
		refuses: []string{"bmc-emulated-simulated"},
	},
	"redfish-requests": {
		group: groupNode, summary: "List the Redfish requests that the node answered",
		text: "Lists the last 4096 requests that came over Redfish, in the order in which they came. A request that " +
			"has had no answer yet is not here.",
		refuses: []string{"bmc-emulated-simulated"},
	},
	"ipmi-requests": {
		group: groupNode, summary: "List the IPMI requests that the node answered",
		text: "Lists the last 4096 requests that came over IPMI, in the order in which they came. It gives the " +
			"length of a request's data and never the data. A login or a ping is no request.",
		refuses: []string{"bmc-emulated-simulated"},
	},
	"level": {
		group: groupNode, summary: "Move the node to another bundle",
		text: "Has the node serve another bundle of its platform, which is a set of firmware versions with the " +
			"answers that go with them. The controllers start again on it, so sessions end and pins go. The machine, " +
			"the clock, the addresses and the protocol faults stay. A move to the bundle that the node is at does " +
			"nothing.",
		example: `{"bundle":"b2"}`,
		refuses: []string{"bad-body", "no-bundle", "bundle-refused", "bundle-not-followed", "bundle-snapshot",
			"bmc-emulated-simulated", "hmc-emulated-simulated"},
	},

	// Clock and schedule.
	"clock": {
		group: groupClock, summary: "Read the clock of the node",
		text: "Gives the instant that the node's clock is at, and how fast the clock runs. Everything that the node " +
			"simulates goes by this clock.",
	},
	"clock-advance": {
		group: groupClock, summary: "Move the clock forward",
		text: "Moves the node's clock forward by up to 24 hours, at once. All that falls due on the way is done at " +
			"its own instant and in order, schedule entries too, before the call answers. A schedule entry cannot make " +
			"this call.",
		example: `{"by":"90s"}`,
		refuses: []string{"bad-body", "bad-request", "host-vm-clock", "bmc-emulator-clock"},
		means:   map[string]string{"bad-request": "The clock cannot go that far. Its last instant is in the year 9999."},
	},
	"clock-scale": {
		group: groupClock, summary: "Set how fast the clock runs",
		text: "Sets how many seconds pass on the node's clock in each real second. At 0 the clock stands still, and " +
			"moves only by `clock-advance`.",
		example: `{"scale":60}`,
		refuses: []string{"bad-body", "bad-request", "host-vm-clock", "bmc-emulator-clock", "linked"},
		means:   map[string]string{"bad-request": "The scale is neither 0 nor from 0.001 to 1000."},
	},
	"schedule": {
		group: groupClock, summary: "List the scheduled acts",
		text: "Lists the acts that wait for their instant, and the last 256 that are over, in the order in which they " +
			"are due. Each that is over says how it ended.",
	},
	"schedule-add": {
		group: groupClock, summary: "Schedule an act",
		text: "Holds an act until an instant of the node's clock, and then makes it as if it were called. The act's " +
			"body is checked now, but what only the node can judge is judged when the act is made: one that is refused " +
			"then is listed as failed. An act that is due at once is made before this call answers. A `level` closes the " +
			"connections of the requests that wait for the node's clock, where the call itself waits for them.",
		example: `{"after":"10m","act":"protocol-faults-add","body":{"kind":"reset","count":1}}`,
		refuses: []string{"bad-body", "no-act", "too-late", "schedule-full", "host-vm-clock", "bmc-emulator-clock"},
		means: map[string]string{"bad-body": "The body is not of this call's form, or the one that it holds is not " +
			"of the act's form, or a value is out of its range."},
	},
	"schedule-clear": {
		group: groupClock, summary: "Cancel a scheduled act",
		text: "Cancels one act that waits, or every one. What is cancelled stays in the list, and an act that was " +
			"made is not undone.",
		example: `{"id":1}`,
		refuses: []string{"bad-body", "no-entry", "not-pending"},
	},

	// Machine and power.
	"machine": {
		group: groupMachine, summary: "Read the state of the machine",
		text: "Gives every state key of the machine with its value, all at one instant. This is what the machine is, " +
			"whatever its controllers show of it.",
	},
	"machine-changes": {
		group: groupMachine, summary: "Read what changed in the machine",
		text: "Gives the changes of the machine's state after one that the caller has seen, oldest first and at " +
			"most 4096. An answer never ends inside an instant: of what changed at one `at` it has all that " +
			"has changed so far, or nothing. `more` says whether to ask again at once. The machine keeps a number " +
			"of changes only. `whole` is false when the caller has to read `machine` again instead. With `wait`, a " +
			"call that would have no change and `whole` true is held until there is a change, until `runValidity` is " +
			"another, until a restore is done or a new life of the machine begins, until the node stops, or until " +
			"the time is over. The wait is in real time, whatever the node's clock does. What came to `runValidity` " +
			"between two calls ends the next wait at once where the call gives the `mark` of the answer before.",
		params: map[string]string{"after": "The number of the last change that the caller has, which is the `seq` of " +
			"the answer before or of `machine`. 0 or none asks from the first.",
			"wait": "How long to hold the answer where there is nothing to tell, as `10s`: `1m` at most. None or 0 " +
				"answers at once.",
			"mark": "The `mark` of the answer before. A call that waits is answered at once where the node's is another. " +
				"None compares nothing."},
		refuses: []string{"bad-body", "busy"},
		means: map[string]string{"bad-body": "The number is not one of 0 or more, or `wait` is not a time from 0 to " +
			"1m."},
	},
	"machine-structure": {
		group: groupMachine, summary: "Read what the machine is made of",
		text: "Gives the parts, the computers, the controllers, the links, the power sources, the choices and the " +
			"signals of the machine, with its state at the same instant. The structure is the same for every machine " +
			"of the kind: a part that is out is still in it, and the state tells that it is out. Two nodes with the " +
			"same `structureDigest` have the same structure.",
	},
	"machine-presentation": {
		group: groupMachine, summary: "Read how the machine is shown",
		text: "Gives the PCI functions that the operating systems find with every part in and working, and where the " +
			"controllers show each state key, over Redfish and IPMI. Firmware that takes effect can change this, and " +
			"`presentationDigest` with it. A controller that runs from its own firmware image is left out, as only " +
			"that firmware knows what it shows. Beside it are the serial numbers, addresses and other numbers of this " +
			"machine's hardware, each with its owner, its places and the number that it started with. No change of these " +
			"gives another digest.",
	},
	"graphql": {
		group: groupMachine, summary: "Ask about the machine in GraphQL",
		text: "Answers a question in [GraphQL](../guides/operator.md#ask-in-graphql) about what the machine is made of, " +
			"its state, and how it is shown, all at one instant. [The schema](schema.graphql) has what can be asked. " +
			"Nothing can be changed by a question. Every refusal has `errors` beside its `reason`. A client that accepts " +
			"`application/graphql-response+json`, and does not prefer `application/json`, is answered with that type.",
		example: `{"query":"{machine {signals(kind: \"temperature\") {signal state {value validity}}}}"}`,
		refuses: []string{"bad-body", "bad-question", "too-deep", "too-much", graphqlOff},
	},
	"machine-power": {
		group: groupMachine, summary: "Read the power of the computers",
		text: "Gives the power state of each computer of the machine.",
	},
	"machine-button": {
		group: groupMachine, summary: "Press a power button",
		text: "Presses the power button of a computer for a moment. A computer that is off starts. One that is on " +
			"asks its OS to shut down, which only an OS that is up can heed. One with no OS modelled goes off. A press " +
			"that has no effect is no refusal.",
		example: `{"computer":"host"}`, refuses: []string{"bad-body", "invalid"},
	},
	"machine-button-hold": {
		group: groupMachine, summary: "Hold a power button down",
		text: "Holds the power button of a computer down. A computer that is on goes off at once, without its OS. " +
			"One that is off starts.",
		example: `{"computer":"host"}`, refuses: []string{"bad-body", "invalid"},
	},
	"machine-reset-button": {
		group: groupMachine, summary: "Press a reset button",
		text: "Presses the reset button of a computer, which starts it again without its OS. Nothing comes of it " +
			"while the power is changing. A computer that is off stays off, unless its hardware file says that a reset " +
			"turns it on.",
		example: `{"computer":"host"}`, refuses: []string{"bad-body", "invalid"},
	},
	"machine-nmi-button": {
		group: groupMachine, summary: "Press an NMI button",
		text: "Presses the button of a computer that sends its OS a non-maskable interrupt. A press that has no " +
			"effect is no refusal.",
		example: `{"computer":"host"}`, refuses: []string{"bad-body", "invalid"},
	},
	"machine-ac-loss": {
		group: groupMachine, summary: "Cut an AC feed",
		text: "Cuts an external feed of the machine. The parts that it alone feeds, such as its power supplies, lose their " +
			"power, and the rest runs on. The last feed takes the AC with it: every computer and part goes off, " +
			"controllers too, which answer nothing, and their sessions end.",
		example: `{"feed":"feed-a"}`, refuses: []string{"bad-body", "invalid", "linked"},
	},
	"machine-ac-restore": {
		group: groupMachine, summary: "Bring an AC feed back",
		text: "Brings back a feed that was cut, and the parts that it feeds have power again. Where the machine had no AC, " +
			"the controllers boot. A computer stays off, unless its hardware file has it start with the AC.",
		example: `{"feed":"feed-a"}`, refuses: []string{"bad-body", "invalid", "linked"},
	},
	"machine-ac-cycle": {
		group: groupMachine, summary: "Cut the AC of a computer and bring it back",
		text: "Takes the AC of a computer away and brings it back in one instant. The controllers boot and sessions " +
			"end. The computer starts again if it was on, and stays off if it was off. The other computers of the " +
			"machine have the same AC and go off, and stay so unless the hardware file has them start with it. " +
			"Firmware that waits for an AC cycle becomes active. A feed that is cut stays so, and the parts " +
			"that it alone feeds go through nothing.",
		example: `{"computer":"host"}`, refuses: []string{"bad-body", "invalid"},
	},

	// Parts.
	"machine-reseat": {
		group: groupParts, summary: "Take a part out and put it back",
		text: "Takes a part out, with all that it carries, and puts the same one back. Its link has its own width " +
			"again, and firmware that waits for an AC cycle becomes active. A flash of it is cut off. It also puts " +
			"back a part that `machine-remove` took out. A bad seat is mended, unless the hardware file says otherwise.",
		example: `{"component":"gpu1"}`, refuses: []string{"bad-body", "invalid"},
	},
	"machine-replace": {
		group: groupParts, summary: "Put a new part in place of one",
		text: "Puts another part of the same kind in the place of one, with a serial number of its own. The faults " +
			"of the old one go with it: a bad seat, a poor health, a hold on its signals. So do its attestation " +
			"symptoms and the firmware that waited. A new BMC, or another controller, holds nothing of the old one's: no " +
			"account that a client made, setting, certificate, log entry, session, task or update. The computers run on. " +
			"One that runs its firmware in an emulator starts from a fresh copy of its image.",
		example: `{"component":"gpu1","serial":"S0002"}`,
		refuses: []string{"bad-body", "invalid", "contradicted", "too-many-numbers", "emulated-own-number"},
		means: map[string]string{
			"bad-body": "The body does not have the form of the call, or it has no `serial` for a part that the machine " +
				"does not have, or states no serial number for.",
			"invalid": "The machine has no such part, or states no serial number for it, or the part cannot have the " +
				"serial number, the identity or the numbers of resources given.",
			"emulated-own-number": "The new controller runs its firmware in an emulator, and the firmware has that number of " +
				"its own. The answer names it.",
		},
	},
	"machine-baseline": {
		group: groupParts, summary: "Take the present numbers as those of the start",
		text: "Has the parts that are in, and the numbers that the hardware has now, count as those that the machine started " +
			"with: the serial number of such a part brings it back after another took its place. It changes no number, and " +
			"`machine-changes` tells of it by the key `q:node.baseline`, whose value goes up by 1. " +
			"Until the first boot of a computer, or this call, `machine-identity` changes the numbers of the start itself.",
		example: `{}`, refuses: []string{"bad-body", "baseline-frozen"},
	},
	"machine-identity-read": {
		group: groupParts, summary: "Read the numbers of the hardware",
		text: "Gives every number that `machine-identity` can change, as it is now: the serial and part numbers, UUIDs, " +
			"MAC addresses and GUIDs of the parts, and the numbers that resources show and no part has, such as the MAC " +
			"address of a BMC's own interface. What it gives can be sent back as it is, which changes nothing.",
	},
	"machine-identity": {
		group: groupParts, summary: "Change the numbers of the hardware",
		text: "Gives the hardware that is in the machine other numbers. It is the same hardware: nothing is taken out or " +
			"loses its power, and its faults, holds and firmware stay. What is not named stays, but that the other " +
			"addresses of a part whose address changes move with it, as far apart as they are, unless they are named " +
			"too. A number that a resource shows and that is a part's changes the part's. One that is no part's changes " +
			"wherever the capture has the same one. All of them are taken or none, and the answer has the numbers of the " +
			"parts and the resources named. A computer that runs has them from its next " +
			"power-on or reset, but for a reboot by its own OS. A controller that runs its firmware in an emulator has " +
			"the addresses under `waiting` from its next start: this call does not start it again.",
		example: `{"parts":{"nic1":{"mac.P1":"02:00:5E:00:30:01"}},"resources":{` +
			`"/redfish/v1/Managers/1/EthernetInterfaces/1":{"mac":"02:00:5E:00:40:01"}}}`,
		refuses: []string{"bad-body", "invalid", "contradicted", "too-many-numbers", "emulated-own-number"},
		means: map[string]string{
			"invalid": "The part or the resource named has no such number, or the text given is none of that kind. The body " +
				"has which, and never the text.",
			"emulated-own-number": "The number is one of a controller's own, and that runs its firmware in an emulator. The " +
				"firmware keeps this number itself or makes it up, and the board has no place where tyto could give it one: no " +
				"network port, and no field of an EEPROM that tyto plays. The numbers of the system, the chassis, the parts " +
				"and the computer's interfaces are the machine's, and can be changed.",
		},
	},
	"machine-remove": {
		group: groupParts, summary: "Take a part out",
		text: "Takes a part out of the machine, with all that it carries. It is absent until `machine-reseat` or " +
			"`machine-replace`. A flash of it is cut off. A BMC that is out answers nothing, and the computers run on. " +
			"The emulator of one that runs its firmware in one is stopped until it is back.",
		example: `{"component":"gpu1"}`, refuses: []string{"bad-body", "invalid"},
	},
	"machine-misseat": {
		group: groupParts, summary: "Seat a part badly",
		text: "Has a part sit badly in its place, until it is reseated or replaced. Its link, and those of the parts " +
			"that it carries, then run at half their width at most, or as the hardware file says.",
		example: `{"component":"gpu1"}`, refuses: []string{"bad-body", "invalid", "absent"},
	},
	"machine-link": {
		group: groupParts, summary: "Set a link of a part or of a port",
		text: "Sets the width that the link of a part runs at, or takes the link of a network port down or up. A " +
			"width stays until it is set again or the part is reseated or replaced. A port stays down until it is " +
			"brought up.",
		example: `{"component":"gpu1","width":8}`, refuses: []string{"bad-body", "invalid", "absent"},
		means: map[string]string{"invalid": "The machine has no such part, link or port, or the width is over the " +
			"link's own, or 64 ports of the computer are down already."},
	},
	"machine-links": {
		group: groupParts, summary: "Set many links at once",
		text: "Sets up to 256 links in one instant, each as `machine-link` does. When one of them is refused, none " +
			"is set.",
		example: `{"links":[{"component":"gpu1","width":8},{"computer":"host","port":"eth0","up":false}]}`,
		refuses: []string{"bad-body", "invalid", "absent"},
		means: map[string]string{"invalid": "The machine has no such part, link or port, or a width is over the " +
			"link's own, or a link is named twice, or more than 64 ports of a computer would be down."},
	},
	"machine-cable": {
		group: groupParts, summary: "Pull or plug a network cable",
		text: "Pulls the cable out of a network port of a computer, or plugs it in. A port with no cable has no " +
			"link, whatever `machine-link` says of it.",
		example: `{"computer":"host","port":"eth0","out":true}`, refuses: []string{"bad-body", "invalid"},
		means: map[string]string{"invalid": "The machine has no such computer or port, or 64 cables of the computer " +
			"are out already."},
	},
	"machine-condition": {
		group: groupParts, summary: "Set the health of a part",
		text: "Gives a part a health, which stays until another is set or an event ends it that the hardware file " +
			"names. Where the hardware file has alarms that give a health for the part, it then has the worst of this one and " +
			"those that the alarms give, and a computer that has such alarms takes one too. A part that is critical " +
			"counts as unhealthy where the power of a computer depends on it.",
		example: `{"component":"gpu1","health":"critical"}`, refuses: []string{"bad-body", "invalid"},
	},
	"alarms": {
		group: groupAlarms, summary: "List the alarms of the machine",
		text: "Lists each alarm of the platform and each that an operator set: what it waits for, what it does, whether it " +
			"is on, and for each key of the machine that it fits whether it stands. Each limit of a signal is there too, as " +
			"`gpu1.temp0.upper-critical`: it is the alarm that the sensor declares of itself, and is always on. All of it is " +
			"of one instant.",
	},
	"alarm": {
		group: groupAlarms, summary: "Read one alarm",
		text:   "Gives one alarm as `alarms` has it. A name that no alarm has is answered with 404.",
		params: map[string]string{"name": "The name of the alarm."},
	},
	"alarms-set": {
		group: groupAlarms, summary: "Set an alarm",
		text: "Adds an alarm, or puts another in the place of the one of its name, one of the platform's too, in the form of " +
			"`alarms` in a hardware file. Where what it waits for is there already it stands at once, or once that has " +
			"lasted for the time given. It stays through a reset of a controller and in a snapshot.",
		example: `{"name":"gpu-warm","when":{"past":"gpu{i}.temp0.upper-critical"},"for":"30s",` +
			`"health":{"of":"gpu{i}","is":"warning"},"log":[{"in":"events"}]}`,
		refuses: []string{"bad-body", "invalid", "alarm-needed", "alarms-full", "bmc-emulated-simulated"},
		means: map[string]string{"invalid": "The machine cannot have the alarm: `at` says where in it, and `why`. " +
			"The name of a limit is no alarm's."},
	},
	"alarms-clear": {
		group: groupAlarms, summary: "Take back an alarm that was set",
		text: "Takes away an alarm that an operator set. One of the platform's goes back to what the platform has, and " +
			"nothing happens where it is that already. What it gave a health or a property goes back, and no log says that " +
			"it is over.",
		example: `{"name":"gpu-warm"}`, refuses: []string{"bad-body", "invalid", "alarm-needed", "bmc-emulated-simulated"},
		means: map[string]string{"invalid": "The machine has no such alarm, or it is a limit of a signal, which `why` says."},
	},
	"alarms-enable": {
		group: groupAlarms, summary: "Turn an alarm on or off, or all of them",
		text: "Has an alarm tell nothing, or tell again: no health, no log, no event, no record over IPMI and no property. " +
			"What a limit does to the machine itself, such as a throttle, goes on. One that stands as it is turned off goes " +
			"back as by `alarms-clear`, and one whose cause is there as it is turned on is as one set then.",
		example: `{"all":true,"enabled":false}`, refuses: []string{"bad-body", "invalid", "bmc-emulated-simulated"},
		means: map[string]string{"invalid": "The machine has no such alarm, or it is a limit of a signal, which `why` says."},
	},
	"limits-set": {
		group: groupAlarms, summary: "Change the number of a limit",
		text: "Gives a limit of a signal another number, or the limits of one side another hysteresis, as a client of the " +
			"controller does by Redfish or IPMI. That is the threshold by which the sensor tells: its health, its state over " +
			"IPMI, the alarms that wait for it, and the numbers that both show. The reading is judged by it at once. What the " +
			"limit does to the machine, such as a throttle or a protection, stays by the number of the hardware file. It is " +
			"kept until `limits-clear`, a factory reset or, where the hardware file says so, a reset of the controller.",
		example: `{"signal":"gpu1.temp0","limit":"upper-critical","number":"85"}`,
		refuses: []string{"bad-body", "invalid", "limit-order", "limit-range", "bmc-emulated-simulated"},
		means: map[string]string{"invalid": "The signal has no such limit, or that is no number that a limit may have. No call " +
			"makes a limit."},
	},
	"limits-clear": {
		group: groupAlarms, summary: "Give a limit its first number back",
		text: "Gives a limit, or a hysteresis, the number that the hardware file or the capture has, and without `limit` all " +
			"those of the signal. The reading is judged at once. Nothing happens where none was changed.",
		example: `{"signal":"gpu1.temp0"}`, refuses: []string{"bad-body", "invalid", "limit-order", "bmc-emulated-simulated"},
		means: map[string]string{"invalid": "The signal has no such limit."},
	},
	"machine-firmware": {
		group: groupParts, summary: "Set a firmware version of a part",
		text: "Writes a version into a slot of a part's firmware, with no image and no controller. A pending " +
			"version becomes active at the reset that the firmware needs, or at once where it needs none. An active " +
			"one can move the node to the bundle that states the versions which the machine then has.",
		example: `{"component":"gpu1","firmware":"fw","slot":"pending","version":"2.0"}`,
		refuses: []string{"bad-body", "invalid"},
	},
	"machine-choose": {
		group: groupParts, summary: "Set a choice of a part",
		text: "Sets one of the choices that a part has in the hardware file, such as a mode that it can work in. A " +
			"pending value becomes active at the reset that the choice needs. A pending value that is the active one " +
			"drops what waits.",
		example: `{"component":"card1","choice":"mode","slot":"pending","value":"Plain"}`,
		refuses: []string{"bad-body", "invalid"},
	},
	"machine-hold": {
		group: groupParts, summary: "Hold a signal at a value",
		text: "Has a signal of the machine, such as a temperature, read one value whatever the machine does. It " +
			"stays until `machine-release`.",
		example: `{"signal":"gpu1.temp0","value":"95"}`, refuses: []string{"bad-body", "invalid"},
	},
	"machine-freeze": {
		group: groupParts, summary: "Freeze a signal at what it reads",
		text:    "Has a signal go on reading what it reads now. It stays so until `machine-release`.",
		example: `{"signal":"gpu1.temp0"}`, refuses: []string{"bad-body", "invalid"},
		means: map[string]string{"invalid": "The machine has no such signal, or the signal has no reading now."},
	},
	"machine-offset": {
		group: groupParts, summary: "Shift a signal by an amount",
		text: "Has a signal read more or less than the machine gives it, by a fixed amount. It stays until " +
			"`machine-release`.",
		example: `{"signal":"gpu1.temp0","by":"7.5"}`, refuses: []string{"bad-body", "invalid"},
		means: map[string]string{"invalid": "The machine has no such signal, or it is a counter or one written with " +
			"an exponent, or the amount is no plain decimal number, or it takes the signal out of its range."},
	},
	"machine-release": {
		group: groupParts, summary: "Release a signal",
		text: "Ends the hold or the freeze of a signal, or its offset where it has neither. A signal with none of " +
			"them stays as it is, and that is no refusal.",
		example: `{"signal":"gpu1.temp0"}`, refuses: []string{"bad-body", "invalid"},
	},
	"machine-input": {
		group: groupParts, summary: "Set an input of the machine",
		text: "Gives an input signal the value that something outside the machine has it at, such as the air that " +
			"comes in. Without a value it takes back what was given: the signal reads what the hardware file has it at, and " +
			"a flow is again what the machine's own fans move. This is no fault. A hold, a freeze or an offset of the " +
			"signal stands over it.",
		example: `{"signal":"psu1.load0","value":"450"}`, refuses: []string{"bad-body", "invalid", "linked"},
		means: map[string]string{"invalid": "The machine has no such signal, or it is no input, or it cannot have " +
			"that value."},
	},
	"machine-inputs": {
		group: groupParts, summary: "Set many inputs at once",
		text: "Gives up to 256 input signals their values, or takes them back, in one instant, each as " +
			"`machine-input` does. When one of them is refused, none is set.",
		example: `{"inputs":[{"signal":"chassis.inlet","value":"27.5"},{"signal":"chassis.airflow"}]}`,
		refuses: []string{"bad-body", "invalid", "linked"},
		means: map[string]string{"invalid": "The machine has no such signal, or it is no input, or it cannot have " +
			"that value, or a signal is named twice."},
	},

	// Host.
	"machine-os": {
		group: groupHost, summary: "Set how an OS answers a shutdown",
		text: "Says what the OS of a computer does when it is asked to shut down: it does so, it ignores that, or " +
			"it does so after a delay.",
		example: `{"computer":"host","response":"delays","delay":"2m"}`, refuses: []string{"bad-body", "invalid"},
	},
	"machine-host-fault": {
		group: groupHost, summary: "Arm a fault of a boot",
		text: "Has a computer fail in its boot in one way, such as a POST that hangs. The next boot that meets the " +
			"fault has it, and a POST that stands at the state given hangs there at once.",
		example: `{"computer":"host","fault":"settings-unconsumed"}`, refuses: []string{"bad-body", "invalid"},
		means: map[string]string{"invalid": "The machine has no such computer, or it boots in no such way, or the " +
			"state is not one that its POST goes through."},
	},
	"machine-host-clear": {
		group: groupHost, summary: "Clear a fault of a boot",
		text: "Clears a fault that `machine-host-fault` or `controller-apply-fails` armed. A POST that hangs goes " +
			"on from there.",
		example: `{"computer":"host","fault":"settings-unconsumed"}`, refuses: []string{"bad-body", "invalid"},
	},
	"machine-console-write": {
		group: groupHost, summary: "Write to a serial console",
		text: "Writes text to the serial console of a computer, as its software would. A client that watches the " +
			"console through a controller sees it.",
		example: `{"computer":"host","text":"login: "}`,
		refuses: []string{"bad-body", "invalid", "guest-console", "not-running"},
	},
	"machine-console": {
		group: groupHost, summary: "Take what was typed at a serial console",
		text: "Gives what clients typed at the serial console of a computer, and forgets it: the next call gives " +
			"only what came since. The node holds at most 4096 bytes. There is nothing to take where the software of a " +
			"virtual machine reads the console itself.",
		example: `{"computer":"host"}`, refuses: []string{"bad-body", "no-computer"},
	},
	"machine-install": {
		group: groupHost, summary: "Install an image on a computer",
		text: "Has an image arrive that installs a computer, and sets versions of its firmware all at once. The " +
			"computer resets, or starts, and runs the install for as long as its hardware file says. The versions are " +
			"active when that ends, and the computer resets once more. Power that is cut before leaves the parts as " +
			"their firmware's rules say.",
		example: `{"computer":"host","images":[{"component":"disk","firmware":"os","version":"2.0"}]}`,
		refuses: []string{"bad-body", "invalid", "ac-off", "transition", "install", "applying", "absent", "dark", "conflict"},
		means: map[string]string{
			"invalid": "The hardware file has no install for the computer, or no controller of it writes such " +
				"firmware, or firmware is named twice, or none of it is of the part that the install is for.",
			"conflict": "A rule of the hardware file keeps the computer from this reset or start. A rule whose name " +
				"has the form of a reason is given by its name instead.",
			"absent": "A part that the image is for is out.",
		},
	},

	// Controllers.
	"controller-clocks": {
		group: groupControllers, summary: "Read the clocks of the controllers",
		text: "Gives the instant that each simulated controller takes it to be. That differs from the node's clock " +
			"where the time of a controller was set, or was lost. A controller that is out of the machine, simulated or not, " +
			"has a `reason` in place of it.",
	},
	"controller-reset": {
		group: groupControllers, summary: "Reset a controller",
		text: "Resets a controller. It answers nothing while it boots, its sessions end unless its platform keeps " +
			"them, and firmware that waits for its reset becomes active. The computers run on. A controller that runs its " +
			"firmware in an emulator is started again with the addresses that `machine/identity` has under `waiting`.",
		example: `{"controller":"bmc"}`,
		refuses: []string{"bad-body", "no-controller", "controller-lost", "absent", "bmc-emulated-simulated"},
	},
	"controller-factory-default": {
		group: groupControllers, summary: "Reset a controller to factory",
		text: "Resets a controller and clears what was stored in it. The settings and the event " +
			"subscriptions that clients made go, the accounts are those that it started with, and there is no " +
			"lockdown. The event log stays.",
		example: `{"controller":"bmc"}`,
		refuses: []string{"bad-body", "no-controller", "controller-lost", "absent", "bmc-emulated-simulated"},
	},
	"controller-lockdown": {
		group: groupControllers, summary: "Lock the BMC against writes",
		text: "Has the BMC refuse the writes of clients, except resets and the identify light, until " +
			"`controller-unlock`. The calls of this API go on as before.",
		example: `{"controller":"bmc"}`,
		refuses: []string{"bad-body", "no-controller", "call-not-taken", "bmc-emulated-simulated", "hmc-emulated-simulated"},
	},
	"controller-unlock": {
		group: groupControllers, summary: "Unlock the BMC",
		text:    "Ends the lockdown of the BMC. One that is not locked stays as it is, and that is no refusal.",
		example: `{"controller":"bmc"}`,
		refuses: []string{"bad-body", "no-controller", "call-not-taken", "bmc-emulated-simulated", "hmc-emulated-simulated"},
	},
	"controller-session-timeout": {
		group: groupControllers, summary: "Set the idle timeout of sessions",
		text: "Sets after how long without a request a Redfish session ends, for those that are open and those to " +
			"come. It stands over what a client sets, and stays when the node moves to another bundle.",
		example: `{"seconds":45}`,
		refuses: []string{"bad-body", "bmc-emulated-simulated"},
	},
	"controller-reports": {
		group: groupControllers, summary: "Stop or run the metric reports",
		text: "Stops the metric reports of a controller, which then show the values that they had, or has them run " +
			"again.",
		example: `{"controller":"satellite","refresh":"stopped"}`,
		refuses: []string{"bad-body", "no-controller", "no-reports", "bmc-emulated-simulated", "hmc-emulated-simulated"},
	},
	"controller-log": {
		group: groupControllers, summary: "Add an entry to a log",
		text: "Has a controller write an entry to one of its logs, such as its event log, with nothing in the " +
			"machine that caused it. The controller set names the entries that a log can have.",
		example: `{"controller":"bmc","log":"sel","entry":"note"}`,
		refuses: []string{"bad-body", "no-controller", "no-log", "no-log-entry", "not-logged", "absent",
			"bmc-emulated-simulated", "hmc-emulated-simulated"},
	},
	"controller-apply-fails": {
		group: groupControllers, summary: "Have the next settings fail to apply",
		text: "Has the settings that clients stage at the BMC fail once, when a boot of the host next applies them. " +
			"The controller then shows the message given.",
		example: `{"controller":"bmc","message":"Synth.1.0.ApplyFailed"}`,
		refuses: []string{"bad-body", "no-controller", "call-not-taken", "unstated-apply", "bmc-emulated-simulated",
			"hmc-emulated-simulated"},
	},
	"desync-arm": {
		group: groupControllers, summary: "Arm a desync of a controller",
		text: "Has a controller go wrong at the next requests of one kind that clients make of it: the machine does " +
			"not do what the controller says, or does it only later. How it goes wrong is as the controller set says. " +
			"`status` lists where the two differ then.",
		example: `{"controller":"bmc","effect":"boot-order","count":1}`,
		refuses: []string{"bad-body", "bad-request", "no-controller", "no-effect", "no-desync", "desync-full",
			"bmc-emulated-request", "hmc-emulated-simulated"},
	},
	"desync-clear": {
		group: groupControllers, summary: "Clear a desync",
		text: "Clears one desync that was armed, or every one with the counts of those before. What is out of step " +
			"already stays so, and what a controller put off is still done at its event.",
		example: `{"id":1}`,
		refuses: []string{"bad-body", "no-entry", "bmc-emulated-request"},
	},
	"attestation-arm": {
		group: groupControllers, summary: "Have a part fail its attestation",
		text: "Has a part show a symptom when a client asks for its measurements or its certificates. It stays " +
			"until `attestation-clear` or a new part.",
		example: `{"part":"gpu1","symptom":"mismatch"}`,
		refuses: []string{"bad-body", "no-attested-part", "bmc-emulated-simulated", "hmc-emulated-simulated"},
	},
	"attestation-clear": {
		group: groupControllers, summary: "Clear a symptom of attestation",
		text:    "Ends one symptom of a part. A symptom that the part does not have is no refusal.",
		example: `{"part":"gpu1","symptom":"mismatch"}`,
		refuses: []string{"bad-body", "no-attested-part", "bmc-emulated-simulated", "hmc-emulated-simulated"},
	},
	"attestation-root": {
		group: groupControllers, summary: "Read the root certificate of attestation",
		text: "Gives the certificate that the certificates of the attested parts lead up to. The node made it for " +
			"tests, so no part proves anything by it. Only a node that signs its measurements has this call.",
	},
	"surface-set": {
		group: groupControllers, summary: "Set the state of a surface",
		text: "Puts the Redfish or the IPMI service of a controller in a state, such as stuck, until another is set " +
			"or the time given is over. The machine and the rest of the controller go on.",
		example: `{"controller":"bmc","surface":"redfish","state":"stuck","for":"1m"}`,
		refuses: []string{"bad-body", "no-controller", "no-surface", "surface-absent", "absent", "controller-dark",
			"bmc-emulated-simulated"},
	},

	// Firmware updates.
	"updates": {
		group: groupUpdates, summary: "List the firmware updates",
		text: "Lists the images that the node expects, the refusals and stalls that are armed, and the updates that " +
			"clients started. The node keeps the last 64 that are over.",
	},
	"update-expect": {
		group: groupUpdates, summary: "Say what an image is",
		text: "Tells the node what an image that a client will send is, by its digest: which versions it sets, or how " +
			"it is refused. This stands over what the platform says of the image. Once an image is named, here or by " +
			"the platform, one that is not is refused as no match. While none is, any image is taken and sets no " +
			"version.",
		example: `{"sha256":"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08","sets":{"gpu.fw":"2.0"}}`,
		refuses: []string{"bad-body", "bad-request", "no-refusal", "no-updates", "expectations-full",
			"already-expected", "bmc-emulated-simulated"},
	},
	"update-expect-clear": {
		group: groupUpdates, summary: "Forget an expected image",
		text:    "Has the node forget what one image is, or every one. An update that has begun goes on.",
		example: `{"id":1}`,
		refuses: []string{"bad-body", "no-entry", "no-updates", "bmc-emulated-simulated"},
	},
	"update-refuse": {
		group: groupUpdates, summary: "Refuse the next updates",
		text: "Has a controller refuse the next updates that clients ask for, in one of the forms that its " +
			"controller set has. It can be of one controller and of one component only.",
		example: `{"form":"bad-image","controller":"bmc","count":1}`,
		refuses: []string{"bad-body", "bad-request", "no-controller", "no-component", "no-refusal", "no-updates",
			"no-capability", "arms-full", "bmc-emulated-simulated", "hmc-emulated-simulated"},
	},
	"update-refuse-clear": {
		group: groupUpdates, summary: "Clear a refusal of updates",
		text:    "Clears one refusal that was armed, or every one. An update that was refused stays so.",
		example: `{"id":1}`,
		refuses: []string{"bad-body", "no-entry", "no-updates", "bmc-emulated-simulated"},
	},
	"update-stall": {
		group: groupUpdates, summary: "Stall the next updates in a phase",
		text: "Has the next updates that come to a phase stay in it, until the stall is cleared. It can be of one " +
			"controller and of one component only.",
		example: `{"phase":"verify","count":1}`,
		refuses: []string{"bad-body", "bad-request", "no-controller", "no-component", "no-phases", "arms-full",
			"bmc-emulated-simulated", "hmc-emulated-simulated"},
	},
	"update-stall-clear": {
		group: groupUpdates, summary: "Clear a stall of updates",
		text:    "Clears one stall, or every one. An update that it holds goes on.",
		example: `{"id":1}`,
		refuses: []string{"bad-body", "no-entry", "no-phases", "bmc-emulated-simulated"},
	},

	// Faults and pins.
	"protocol-faults": {
		group: groupFaults, summary: "List the protocol faults",
		text: "Lists the faults that the node holds, oldest first, each with how often it applied. One whose count or " +
			"time is used up stays until it is cleared.",
	},
	"protocol-faults-add": {
		group: groupFaults, summary: "Add a protocol fault",
		text: "Has the node spoil the answers to some requests: hold them back, cut them off, or give another in " +
			"their place. Which requests is as the fault says, and all of its surface where it says nothing. Where " +
			"several match a request, the first that was added applies. The machine knows nothing of it.",
		example: `{"kind":"status","status":503,"retryAfter":"30","method":"GET","path":"/redfish/v1/Systems/*","count":2}`,
		refuses: []string{"bad-body", "bad-request", "faults-full", "no-ipmi", "bmc-emulated-request"},
		means: map[string]string{"bad-request": "The members do not make a fault that the surface can apply, such as " +
			"a path that is no pattern, a delay over 24 hours, or an answer of 204 whose `body` is not `empty`."},
	},
	"protocol-faults-clear": {
		group: groupFaults, summary: "Clear a protocol fault",
		text:    "Clears one fault, or every one. The next requests are answered as if it had not been.",
		example: `{"id":1}`, refuses: []string{"bad-body", "no-entry"},
	},
	"pins-set": {
		group: groupFaults, summary: "Pin a value of a resource",
		text: "Has a controller show a value of your choice at one place of a resource, whatever the machine does. " +
			"The place is a JSON pointer, or a metric of a report. A pin of the same place is replaced. It stays until " +
			"`pins-clear`, a move to another bundle or a restore. The machine knows nothing of it.",
		example: `{"controller":"bmc","path":"/redfish/v1/Systems/1","pointer":"/Status/Health","value":"Critical"}`,
		refuses: []string{"bad-body", "bad-request", "no-pin-target", "pins-full", "bmc-emulated-request",
			"hmc-emulated-simulated"},
		means: map[string]string{"bad-request": "The resource has no such member or metric, or it is not one value, " +
			"or it cannot be pinned to the value given."},
	},
	"pins-clear": {
		group: groupFaults, summary: "Clear a pin",
		text:    "Clears the pin of one place, which then shows what the controller has.",
		example: `{"controller":"bmc","path":"/redfish/v1/Systems/1","pointer":"/Status/Health"}`,
		refuses: []string{"bad-body", "no-entry", "bmc-emulated-request", "hmc-emulated-simulated"},
	},

	// Snapshots.
	"snapshot": {
		group: groupSnapshots, summary: "Save the state of the node",
		text: "Gives the state of the machine and of its controllers at this instant, as one JSON object for " +
			"`restore`. It holds digests of the passwords of accounts, so keep it as you keep a secret. Pins, protocol " +
			"faults and the schedule are not in it.",
		refuses: []string{"host-on", "bmc-emulated-simulated", "hmc-emulated-simulated"},
	},
	"snapshot-take": {
		group: groupSnapshots, summary: "Keep a snapshot in the node",
		text: "Takes a snapshot and keeps it in the node under a name, for `snapshot-taken`. The node keeps only " +
			"the last. A schedule entry can make this call, which is how to have the state at an exact instant.",
		example: `{"name":"before-update"}`,
		refuses: []string{"bad-body", "host-on", "bmc-emulated-simulated", "hmc-emulated-simulated"},
	},
	"snapshot-taken": {
		group: groupSnapshots, summary: "Read the snapshot that the node keeps",
		text:    "Gives the snapshot that `snapshot-take` kept under a name.",
		params:  map[string]string{"name": "The name that the snapshot was taken under."},
		refuses: []string{"bad-body", "not-taken", "host-on", "bmc-emulated-simulated", "hmc-emulated-simulated"},
		means: map[string]string{
			"bad-body": "The name is missing, or is not of 1 to 64 characters.",
			"host-on": "The snapshot could not be taken: the computer in a virtual machine was on, or its power was " +
				"changing.",
		},
	},
	"restore": {
		group: groupSnapshots, summary: "Put a saved state back",
		text: "Has the machine and its controllers be as a snapshot says, at the instant that the node's clock has " +
			"now. The body is what `snapshot` or `snapshot-taken` gave, from a node of the same platform. Pins, " +
			"attestation symptoms and updates under way go. A schedule entry cannot make this call. The example shows " +
			"only the outline of one.",
		example: `{"format":1,"machine":{},"controllers":{}}`,
		refuses: []string{"bad-body", "not-snapshot", "host-on", "snapshot-host-on", "bmc-emulated-simulated",
			"hmc-emulated-simulated"},
	},
	"restore-check": {
		group: groupSnapshots, summary: "Ask whether a saved state could be put back",
		text: "Judges a snapshot as `restore` would now, with the same body and the same refusals, and changes nothing. " +
			"Ask every node of a site before you restore the first. The node may change until then, so `restore` judges " +
			"again. A schedule entry cannot make this call. The example shows only the outline of a snapshot.",
		example: `{"format":1,"machine":{},"controllers":{}}`,
		refuses: []string{"bad-body", "not-snapshot", "host-on", "snapshot-host-on", "bmc-emulated-simulated",
			"hmc-emulated-simulated"},
	},
}

// reasonTexts say what each reason means, where a call's own texts do not.
var reasonTexts = map[string]reasonText{
	"busy":     {503, "Too many calls wait already. Ask without `wait`, or later."},
	"bad-body": {400, "The body is not of this call's form, or a value in it is out of its range."},
	"bad-request": {400, "The call is refused for a cause that has no word of its own, such as a value that is " +
		"out of its range."},
	"invalid":         {400, "The machine does not have what the call names, or it cannot have the value given."},
	"no-controller":   {400, "The node has no such controller."},
	"contradicted":    {400, "Two texts are given for what is one number."},
	"baseline-frozen": {409, "A computer has booted, or the call was made before, and `again` was not given."},
	"alarm-needed": {409, "Another alarm that was set waits for the health " +
		"that this one gives, and for no other. Clear that one first."},
	"alarms-full": {409, "The machine has 256 alarms, or those that were set would wait for over 16384 keys in all."},
	"limit-order": {409, "The limits of the signal would be out of order, such as a caution past a critical one, or their " +
		"hysteresis as wide as the lower and the upper ones are apart."},
	"limit-range": {409, "The record that the sensor has over IPMI cannot hold the number, or the hysteresis is so " +
		"wide that no reading would be back."},
	"too-many-numbers": {409, "The machine would hold more numbers than a snapshot can."},
	"no-computer":      {400, "The node has no such computer."},
	"call-not-taken": {400, "The controller does not take this call. Only the BMC does, and an apply can fail only " +
		"where it powers a computer."},
	"no-component":     {400, "No controller that this is for flashes such a component."},
	"no-surface":       {400, "The node has no such surface."},
	"no-attested-part": {400, "No controller attests such a part."},
	"no-effect":        {400, "The controller set has no desync of that kind of request."},
	"no-log":           {400, "The controller models no such log."},
	"no-log-entry":     {400, "The log can have no such entry."},
	"faults-full":      {400, "The node holds 64 protocol faults, which is the most that it can."},
	"no-ipmi":          {400, "The fault is one of IPMI, and the node serves none."},
	"no-pin-target":    {400, "The controller answers no such resource."},
	"no-refusal":       {400, "No controller that this is for has such a refusal."},
	"unstated-apply":   {400, "The controller set has no failure that shows that message."},
	"no-bundle":        {400, "The platform has no such bundle."},
	"bundle-refused":   {400, "The node cannot serve that bundle."},
	"not-snapshot":     {400, "The body is not a snapshot that this node could have saved."},
	"no-entry":         {400, "The node holds nothing of that id, or no pin at that place."},
	"bad-question":     {400, "The question is no GraphQL, or asks for what the schema does not have."},
	"too-deep":         {400, "The question has fields within fields more than 16 deep."},
	"too-much": {400, "The question visits more than 30000 parts, keys and places, each counted as often as it comes by it, " +
		"has more than 1000 fields or more than 16 operations and fragments, asks for more than some 2 MiB, or has so many " +
		"variables, spreads and lists that it would take long to check."},
	readOnly:   {403, "The token may only read, and this call is the admin's alone. Its body was not read."},
	graphqlOff: {404, "The node was started with `--graphql=false`."},
	"no-act":   {400, "There is no such act on this node, or it is one that no schedule entry can make."},
	"too-late": {400, "The act would be due more than 720 hours ahead, or after the last instant that the " +
		"clock can reach."},

	"conflict":           {409, "The node's state does not allow it, for a cause that has no word of its own."},
	"ac-off":             {409, "The machine has no AC."},
	"transition":         {409, "The power of the computer is changing, or it is in a reset."},
	"install":            {409, "An image is being installed on the computer."},
	"applying":           {409, "A part that the image is for is being flashed."},
	"dark":               {409, "A flash left a part that the image is for dead, and it has to be replaced first."},
	"guest-console":      {409, "The software of a virtual machine, or a program, writes this console itself."},
	"not-running":        {409, "The computer is not running, so nothing writes to its console."},
	"absent":             {409, "The part, or the controller that the call is on, is out of the machine."},
	"linked":             {409, "A plant drives the machine and says this itself, over the edge calls. Act on the plant."},
	"host-vm-clock":      {409, "The computer runs in a virtual machine, whose clock the node cannot move."},
	"bmc-emulator-clock": {409, "The BMC runs its firmware in an emulator, whose clock the node cannot move."},
	"bmc-emulated-request": {409, "The BMC runs its firmware in an emulator, whose requests and answers the node " +
		"does not read or change."},
	"bmc-emulated-simulated": {409, "The BMC runs its firmware in an emulator, and this call is only for a simulated " +
		"one."},
	"hmc-emulated-simulated": {409, "The HMC runs its firmware in an emulator, and this call needs a simulated one."},
	"emulated-own-number": {409, "The controller runs its firmware in an emulator, and the firmware has the " +
		"number of its own."},
	"host-on": {409, "The computer runs in a virtual machine and is on, or its power is changing. Turn " +
		"it off first."},
	"snapshot-host-on": {409, "The snapshot has a computer on, or its power changing, that runs in a virtual " +
		"machine here. It has to be off."},
	"bundle-not-followed": {409, "The firmware steps of the platform do not lead from here to that bundle."},
	"bundle-snapshot":     {409, "That bundle cannot hold the state that the node has now."},
	"pins-full":           {409, "The node has no room for the pin. It holds 256, and 64 KiB of their values."},
	"not-taken": {409, "The node keeps no snapshot of that name. None was taken yet, or another was taken " +
		"since."},
	"no-reports":        {409, "The controller has no metric reports."},
	"not-logged":        {409, "The log did not take the entry. It is full, or its controller is down."},
	"no-desync":         {409, "The controller set has no desync."},
	"desync-full":       {409, "The controller holds 64 desyncs, which is the most that it can."},
	"no-updates":        {409, "No controller of the node takes firmware updates."},
	"no-capability":     {409, "This controller takes no firmware updates, though another one does."},
	"expectations-full": {409, "The node expects 64 images, which is the most that it can."},
	"already-expected":  {409, "The node expects an image of that digest already."},
	"arms-full":         {409, "The node holds 64 of these, which is the most that it can."},
	"no-phases":         {409, "No controller that this is for runs its updates in phases."},
	"surface-absent":    {409, "The controller has no such surface at the bundle that the node is at."},
	"controller-lost": {409, "The controller runs its firmware in an emulator that was lost or did not start. " +
		"An AC cycle, a reseat or a replacement of its part starts it again."},
	"controller-dark": {409, "The part that holds the controller's own firmware is dead."},
	"schedule-full":   {409, "256 acts wait already, which is the most that can."},
	"not-pending":     {409, "The act does not wait any more: it is being made, or it is over."},
}
