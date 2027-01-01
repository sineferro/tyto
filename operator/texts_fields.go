// SPDX-License-Identifier: BSD-3-Clause

package operator

import "maps"

// Texts that several members share.
const (
	aComputer    = "The name of the computer in the hardware file, such as `host`."
	aComponent   = "The name of the part in the hardware file, such as `gpu1`."
	aController  = "The name of the controller, such as `bmc`."
	aSignal      = "The name of the signal in the hardware file, such as `gpu1.temp0`."
	aFirmware    = "The name of the firmware. A part can have more than one."
	aSlot        = "`active` for what is in use now, `pending` for what waits for the reset that it needs."
	aPort        = "The name of the network port, as the system that is served lists it."
	aUp          = "True for a link that is up, false for one that is down."
	aWidth       = "The width to run at, in lanes, up to the link's own. 0 is no link."
	aResource    = "The path of the resource, such as `/redfish/v1/Systems/1`."
	aPointer     = "The place in the resource, as a JSON pointer such as `/Status/Health`."
	aMetric      = "The metric in the report, by its `MetricId`."
	aMetricValue = "The metric in the report, by its `MetricProperty`."
	anID         = "The id that a clear names it by."
	anEntryToGo  = "The id of the one to clear, as the call that made it or the list gives it."
	aCountOfOne  = "How many times it applies. 1 when left out, and 0 for no limit."
	aCountHeld   = "How many times it can apply. Not here when there is no limit."
	anApplied    = "How many times it applied."
	aWindow      = "When it applies. From now on, with no end, when left out."
	aWindowHeld  = "When it applies. Not here when that is always."
	aFaultMethod = "The HTTP method of the requests that it is for. Any when left out. `GET` is for `HEAD` too."
	aFaultPath   = "The path of the requests that it is for. `*` in it stands for any text with no slash. Any path " +
		"when left out."
	aProbability = "How likely it is to apply to a request that it is for, over 0 and up to 1. 1 when left out."
	aFaultCount  = "How many requests it applies to. No limit when left out, or 0."
	aNetFn       = "The network function of the requests that it is for, an even number. Any when left out."
	aCommand     = "The command of the requests that it is for, which needs `netFn`. Any when left out."
	aPinned      = "The value to show, in JSON."
	aSets        = "The version that it sets, by kind of part and name of firmware, as `gpu.fw`."
	aNow         = "The instant of the node's clock that the answer is of."
	aSeq         = "The number of the last change that the answer has. Give it as `after` to `machine-changes` to read " +
		"on."
	aLife = "The number of the node's life. " +
		"A move to another bundle begins a new one. Changes are numbered within one life."
	aStructureDigest = "The digest of the machine's structure, the same for every machine of the kind. No act, fault or " +
		"firmware changes it."
	aPresentationDigest = "The digest of how the machine is shown. Read `machine-presentation` again when it changes."
	anOwner             = "The computer or the part that the key is of, or `node`. Not here when that is not known."
	aStateKey           = "The state key: a part or computer, and what of it."
	aValidity           = "Why the value cannot be read: `unpowered`, `absent`, `failed` or `not-sampled`, or `withheld` for a " +
		"token that may only read, of a setting, an image's address or an alarm that was set, which may be or have a " +
		"password. Not here when it can."
	noDiffer      = "Null for none, and for a token that may only read where the key is of a setting or an image."
	noSeed        = "Empty for a token that may only read."
	anUpdateCtl   = "The controller that it is for. Any when left out."
	anUpdatePart  = "The part that it is for, by its name in the hardware file. Any when left out."
	anIPMICode    = "The completion code of the answer. Not here when there was none."
	anIPMIFault   = "The kind of the protocol fault that applied. Not here when none did."
	anIPMILevel   = "The privilege level of the session as the request came, as IPMI numbers it."
	anIPMILength  = "How many bytes of data the request had."
	anIPMISession = "The number of the session. 0 outside a session."
	anIPMIChannel = "The number of the channel that it came on."
	anIPMINetFn   = "The network function."
	anIPMICommand = "The command of the network function."
	whenCame      = "When the request came."
	whenDone      = "When it was answered, or given up."
)

// fieldTexts are the texts of the members of each body, by the name of its schema and then its own.
var fieldTexts = map[string]map[string]string{
	"Alarm": withRule(map[string]string{
		"name": "The name of the alarm.", "enabled": "Whether it is on. One that is off tells nothing.",
		"of": "`platform` for one that the hardware file has, `operator` for one that was set, `sensor` for a limit of a " +
			"signal.",
		"changed": "True for one of the platform's that is not as the node started with it, which is off with `--alarms=off`. " +
			"`alarms-clear` gives that back. True for a limit whose number or hysteresis was changed, by an operator or by a " +
			"client of the controller, and `limits-clear` gives that back.",
		"limit": "What the reading is held to, of a limit. `limits-set` changes it.",
		"parts": "The keys of the machine that it waits for. Each stands by itself.",
	}),
	"SetAlarm": withRule(map[string]string{
		"name": "The name of the alarm, one of the platform's to change that.", "enabled": "False for one that tells nothing " +
			"until it is turned on. True when left out.",
	}),
	"AlarmCause": {
		"past": "The limit of a signal that has to be passed, such as `gpu{i}.temp0.upper-critical`. `{i}` is any number, " +
			"and `{name*}` any text with no dot. Give this or `key`.",
		"key": "The key of the machine that has to be there, such as `f:psu{n}.absent`.",
		"is": "The value that the key has to have. Any when left out. For a token that may only read it is `withheld` " +
			"where it may be a secret.",
	},
	"AlarmLimit": {
		"number": "The number that the reading passes, by which the controller tells. Empty while a client of the controller " +
			"has taken the threshold out.",
		"hysteresis": "By more than how much the reading has to be back from the number. Not here for any.",
		"metal": "The number of the hardware file or the capture where `number` is another now. What the limit does to the " +
			"machine, such as a throttle, goes by this one.",
	},
	"SetLimit": {
		"signal": "The signal, such as `gpu1.temp0`.",
		"limit": "The limit, such as `upper-critical`, or `upper-hysteresis` or `lower-hysteresis` for that of all the limits " +
			"of one side.",
		"number": "The number, as a hardware file has one: with 9 digits before the point at the most, and 6 after it.",
	},
	"ClearLimits": {
		"signal": "The signal, such as `gpu1.temp0`.",
		"limit":  "The limit or the hysteresis, by the words of `limits-set`. All of the signal when left out.",
	},
	"AlarmHealth": {
		"of": "The part or the computer, which may have the holes of the cause, such as `gpu{i}`.",
		"is": "The health that it has at best.",
	},
	"AlarmLog": {
		"in":       "The name of the log in the controller set.",
		"entry":    "The entry that says that the alarm stands. Without `entry` and `clear` a message of DMTF does.",
		"clear":    "The entry that says that it is over.",
		"standing": "True to say it again as the controller comes up while the alarm stands.",
	},
	"AlarmProperty": {
		"at": "The place, as the path of a resource, `#` and a JSON pointer. It may have the holes of the cause.",
		"to": "The value, of the type that the property has.",
	},
	"AlarmPart": {
		"key": aStateKey, "owner": "The part or the computer that the key is of. Not here for one of neither.",
		"stands": "Whether the alarm stands by this key.", "since": "When it came to stand. Only while it stands.",
		"value": "The value of the key as it came to stand, such as a reading. Not here for a key without one, or while it " +
			"does not stand. A token that may only read gets none that may be a secret.",
		"due": "When it will stand, where its cause is there and has not lasted long enough yet.",
		"worsens": "The part or the computer whose health is worse while the alarm stands by this key, such as `gpu1` where " +
			"the alarm has `gpu{i}`. Here also while it does not stand. Not here for an alarm with no `health`.",
	},
	"AlarmName":       {"name": "The name of the alarm."},
	"EnableAlarm":     {"name": "The name of the alarm.", "enabled": "Whether it is on from now on."},
	"EnableAllAlarms": {"all": "True, for every alarm that the machine has.", "enabled": "Whether they are on from now on."},
	"AddSchedule": {
		"act":   "The operation id of the act, such as `machine-button`.",
		"after": "How long from now the act is due, up to `720h`. Give this or `at`.",
		"at":    "When the act is due. One that has gone by is due now. Give this or `after`.",
		"body":  "The body that the act takes.",
	},
	"Advance":  {"by": "How far to go, over `0s` and up to `24h`."},
	"Answered": {"data": "The answer, in the form of the question.", "extensions": "What all of the answer is of."},
	"AppendLog": {"controller": aController, "entry": "The name of the entry in the controller set.", "log": "The " +
		"name of the log in the controller set."},
	"ApplyFails": {"controller": aController, "message": "The id of the message to show, one that the controller set " +
		"states for a failed apply."},
	"ArmDesync": {
		"controller": aController,
		"count":      aCountOfOne,
		"effect": "The kind of request that goes wrong, such as `power-on` or `boot-order`. The controller set has " +
			"those that can.",
		"window": aWindow,
	},
	"ArmID": {"id": anID},
	"ArmWindow": {
		"after": "How long after it was armed it begins. Not here when that is at once.",
		"for":   "How long it lasts from there. Not here when it has no end.",
	},
	"ArmedRefusal": {
		"applied": anApplied, "component": anUpdatePart, "controller": anUpdateCtl, "count": aCountHeld,
		"form": "The refusal that is given.", "id": anID, "window": aWindowHeld,
	},
	"ArmedStall": {
		"applied": anApplied, "component": anUpdatePart, "controller": anUpdateCtl, "count": aCountHeld,
		"id": anID, "phase": "The phase that updates are held in.", "window": aWindowHeld,
	},
	"AttestationRoot": {"root": "The certificate, in PEM."},
	"AttestationSymptom": {
		"part": "The name of the part that is attested, such as `gpu1`.",
		"symptom": "`mismatch` measures other than expected, with a good signature. `missing-certificate` leaves the " +
			"certificate out. `recovery` measures as if the part ran its recovery image.",
	},
	"Baseline": {"again": "True to take the numbers anew after the machine's first boot, or after an earlier call."},
	"Cable":    {"computer": aComputer, "out": "True to pull the cable, false to plug it in.", "port": aPort},
	"Captured": {"digest": "The digest of what the capture holds.", "name": "The name of the capture in the " +
		"roost."},
	"Choose": {"choice": "The name of the choice in the hardware " +
		"file.", "component": aComponent, "slot": aSlot, "value": "One of the values of the choice."},
	"ClearFaultsAll":  {"all": "True, to clear every one."},
	"ClearFaultsByID": {"id": anEntryToGo},
	"Clock": {"now": aNow, "scale": "How many seconds pass on the node's clock in a real one. 0 when it " +
		"stands still."},
	"Component":     {"component": aComponent},
	"Computer":      {"computer": aComputer},
	"ComputerPower": {"computer": aComputer, "power": "`off`, `powering-on`, `on` or `powering-off`."},
	"Condition":     {"component": aComponent, "health": "The health that the part has from now on."},
	"ConsoleTyped": {
		"base64": "The bytes typed, in base64, where they are not all UTF-8. `text` is then empty.",
		"text":   "What was typed, empty for nothing.",
	},
	"ConsoleWrite": {"computer": aComputer, "text": "The text to write, as it is to come out. No new line is added."},
	"Controller":   {"controller": aController},
	"ControllerClock": {"controller": aController,
		"now":    "The instant that the controller takes it to be. Not here when there is a `reason`.",
		"reason": "Why it shows none: `absent` for a controller that is out of the machine. Not here for one that is in."},
	"Desync": {"controllers": "Each controller that can be out of step with the machine."},
	"DesyncArmed": {"applied": anApplied, "count": aCountHeld, "effect": "The kind of request that goes " +
		"wrong.", "id": anID, "window": aWindowHeld},
	"DesyncCause": {
		"at": "When it came about.",
		"by": "`act` for a desync that was armed, `pattern` for one that the controller set has by itself, " +
			"`stale` for a surface that is stale.",
		"effect":  "The kind of request that went wrong. Not here for a surface that is stale.",
		"id":      "The id of the desync that was armed. Not here when none was.",
		"outcome": "How it went wrong, in the words of the controller set. Not here for a surface that is stale.",
	},
	"DesyncController": {
		"armed":      "The desyncs that are armed.",
		"controller": aController,
		"deferred":   "What the controller took from a client and does later.",
		"differs":    "The values that the controller has otherwise than the machine.",
		"dropped":    "How many requests the controller took and did not do.",
		"overflow":   "How many it could not put off, because it had put off as many as it can.",
		"refused":    "What it put off and the machine then refused.",
		"unlisted":   "How many more values differ than `differs` has room for. Not here when none do.",
	},
	"DesyncDeferred": {
		"at": "When the controller took it.", "effect": "The kind of request.", "id": "The number of this one.",
		"until": "The event that it waits for: `host-reset`, `dc-cycle`, `ac-cycle`, `controller-reset` or `power-on`.",
	},
	"DesyncDiffer": {
		"belief":  "The value that the controller has. " + noDiffer,
		"cause":   "What put the two out of step.",
		"key":     aStateKey,
		"surface": "The surface that shows the value of the controller, such as `redfish`.",
		"truth":   "The value that the machine has. " + noDiffer,
	},
	"DesyncRefusal": {
		"at": "When the machine refused it.", "effect": "The kind of request.", "id": "The number that it had among " +
			"those put off.",
		"outcome": "What the machine said to it, such as `refused` or `unreachable`.",
	},
	"Divergence": {
		"count": "How many times it was seen. Not here for one that is not counted.",
		"from":  "Where it is known from. Not here for one that the node saw itself.",
		"kind":  "What kind it is, such as `expand-bounds` or `ipmi-only`.",
		"what":  "What differs. Not here when the kind says it all.",
		"where": "Where it is, such as an account or a computer. Not here when it has no one place.",
	},
	"ExpectImage": {
		"refuse": "The name of the refusal that the image meets, one that a controller set has. Give this or `sets`.",
		"sets": "The version that the image sets, by kind of part and name of firmware, as `gpu.fw`. Give this or " +
			"`refuse`.",
		"sha256": "The SHA-256 digest of the image, in lower-case hex.",
	},
	"ExpectedImage": {"id": anID},
	"Failure": {
		"at": "When it failed.",
		"kind": "`panic` for a defect of the simulator, `listen` for a socket that could not be opened again, `host` " +
			"for a host that was lost, `controller` for an emulated controller that was.",
		"marker": "The word that finds the line of the node's log that tells of it.",
		"unit":   "Where in the node: a surface, a controller or a computer.",
	},
	"Wrong": {
		"failures":          "As in `status`. Not here when there are none.",
		"scheduleFailed":    "As in `status`. Not here when it is 0.",
		"solCharactersLost": "As in `status`. Not here when it is 0.",
	},
	"Fault": {
		"added":   "When it was added. Its window counts from there.",
		"applied": anApplied,
		"body":    "The body of the answer: `error`, `empty` or `given`. Only for `status`.",
		"bytes": "After how many bytes of its body the answer is cut or held. Not here for a kind that does " +
			"neither, or for a `hang` that sends nothing.",
		"code":        "The completion code that it answers with. Only for `ipmi-code`.",
		"command":     "The command that it is for. Not here for any.",
		"count":       aCountHeld,
		"delay":       "How long it holds a request. Only for `latency` and `ipmi-latency`.",
		"given":       "The body that it answers with. Only for `status`.",
		"holding":     "How many connections it holds open now.",
		"id":          anID,
		"kind":        "What it does, as `protocol-faults-add` has it.",
		"method":      "The HTTP method that it is for. Not here for any.",
		"netFn":       "The network function that it is for. Not here for any.",
		"path":        "The path that it is for, as a pattern. Not here for any.",
		"probability": "How likely it is to apply to a request that it is for, up to 1.",
		"retryAfter":  "The `Retry-After` header that it answers with. Only for `status`.",
		"status":      "The HTTP status that it answers with. Only for `status`.",
		"window":      aWindowHeld,
	},
	"Feed":     {"feed": "The name of the external feed in the hardware file, such as `feed-a`."},
	"Firmware": {"component": aComponent, "firmware": aFirmware, "slot": aSlot, "version": "The version to have there."},
	"Fixture": {
		"age":        "How long before now it was taken, by the node's clock.",
		"controller": aController,
		"level":      "The firmware level that it is of.",
		"taken":      "When it was taken.",
	},
	"Hold": {"signal": aSignal, "value": "The value to read, as a decimal number in a text."},
	"HostFault": {"computer": aComputer, "fault": "`post-hang` hangs in the POST, `settings-unconsumed` does not " +
		"read the settings that wait, `override-ignored-once` ignores a boot override once, `no-bootable-device` finds " +
		"nothing to boot.", "state": "The state of the POST to hang in. Only for `post-hang`, which needs it."},
	"HostFaultClear": {"computer": aComputer, "fault": "The fault to clear. `settings-apply-fails` is the one that " +
		"`controller-apply-fails` arms."},
	"IPMILogEntry": {
		"at": whenCame, "channel": anIPMIChannel, "code": anIPMICode, "command": anIPMICommand,
		"done": whenDone, "fault": anIPMIFault,
		"length": anIPMILength, "netFn": anIPMINetFn, "privilege": anIPMILevel, "session": anIPMISession,
	},
	"IPMIRequest": {
		"channel": anIPMIChannel, "code": anIPMICode, "command": anIPMICommand, "fault": anIPMIFault,
		"length": anIPMILength, "netFn": anIPMINetFn, "privilege": anIPMILevel, "session": anIPMISession,
	},
	"Input": {"signal": aSignal, "value": "The value to have, as a decimal number in a text. When left out, the one " +
		"that it was given is taken back."},
	"Inputs": {"inputs": "The inputs to set, none of them twice."},
	"Install": {"computer": aComputer, "images": "The versions that the image sets, one at least of the part that " +
		"the hardware file has the install for."},
	"InstallImage": {"component": aComponent, "firmware": aFirmware, "version": "The version that it has after the " +
		"install."},
	"Level": {"bundle": "The name of the bundle in the platform."},
	"Links": {"links": "The links to set, none of them twice."},
	"MachineChange": {
		"at":       "When it changed.",
		"gone":     "True where the machine has the key no more.",
		"key":      aStateKey,
		"seq":      "The number of the change. A later change has a higher one.",
		"validity": aValidity,
		"value": "The value from then on. Not here when it cannot be read, or the key is gone. The key of a limit that is no " +
			"longer passed goes with the reading that is back from it.",
	},
	"MachineStructure": {
		"seed":               "The node's seed, as `status` has it. " + noSeed,
		"structure":          "What the machine is made of.",
		"life":               aLife,
		"now":                aNow,
		"seq":                aSeq,
		"state":              "Every key that the machine has.",
		"structureDigest":    aStructureDigest,
		"presentationDigest": aPresentationDigest,
	},
	"Structure": {
		"computers":   "The computers, by name.",
		"controllers": "The controllers, by name.",
		"components":  "The parts, by name.",
		"links":       "The links that parts have to their bus.",
		"power":       "The sources of power.",
		"signals":     "The signals that the hardware file names.",
	},
	"StructureComputer": {
		"computer": aComputer,
	},
	"StructureController": {
		"controller": aController,
		"component":  "The part that it is. Not here when the hardware file has none for it.",
		"computer":   "The computer whose power it is wired to. Not here when it is wired to none.",
		"from":       "The controller by which clients reach it. Not here when they reach it directly.",
	},
	"StructureComponent": {
		"component": aComponent,
		"kind":      "The kind of part, as the hardware file names it.",
		"class":     "The class of the part. Not here when the hardware file gives none.",
		"board":     "The part that carries it. Not here when the hardware file names none.",
		"parent": "The computer or the part whose resets and power reach it. Not here for a part that follows the whole " +
			"machine.",
		"firmware": "The names of the kinds of firmware that it runs. Not here when it runs none.",
		"choices":  "What can be chosen for it. Not here when nothing can.",
	},
	"StructureChoice": {
		"choice": "The name of the choice in the hardware file.",
		"values": "The values that it can have. The first is the one that it starts at.",
	},
	"StructureLink": {
		"component": aComponent,
		"width":     "The most lanes that the link has.",
	},
	"StructureSource": {
		"source":   "The name of the source in the hardware file, such as `psu1`.",
		"external": "True for one from outside the machine, which `machine-ac-loss` takes away.",
		"feeds":    "The names of the parts that it feeds.",
	},
	"StructureSignal": {
		"signal": aSignal,
		"owner":  "The computer or the part that it is of, or `node`. Empty when that is not known.",
		"kind": "What it is, in the one unit that the kind has: `temperature` (degrees Celsius), `power` (watts), " +
			"`energy` (joules), `voltage` (volts), `current` (amperes) or `rotation` (revolutions per minute), or with no " +
			"unit `module`, `slot` or `tray-index`. More kinds may come. Not here where the hardware file does not say.",
		"input": "True for one that takes its value from outside the machine. Not here for any other.",
	},
	"MachinePresentation": {
		"life":               aLife,
		"seq":                "The number of the last change that `numbers` and `baseline` have.",
		"structureDigest":    aStructureDigest,
		"presentationDigest": aPresentationDigest,
		"baseline":           "What the hardware counts as having started with. No digest tells it.",
		"numbers": "Every number of the hardware that `machine-identity` can change, each once. They are this machine's " +
			"own, and no digest tells them.",
		"pci":     "The PCI functions of each computer that has a layout.",
		"redfish": "Where Redfish shows state keys, with a row for each property and key.",
		"ipmi":    "The IPMI sensors that read state keys, with a row for each sensor and key.",
	},
	"MachineBaseline": {
		"frozen": "Whether a computer has booted, or `machine-baseline` was called, so that a number that changes is " +
			"another than the baseline's.",
		"replaced": "The parts that came in place of the first ones.",
	},
	"MachineNumber": {
		"name": "What the number is: `serial`, `part-number`, `uuid`, `guid` or `mac`, those of a part's ports with the port.",
		"owner": "What has the number: the part, else the controller that brings it, else the computer whose system shows it, " +
			"else `node`.",
		"ownerKind": "What the owner is.",
		"value":     "The number that the machine has now, whatever a client wrote over it at one of its places.",
		"baseline":  "The number that the hardware counts as having started with. Not here when that is not known.",
		"replaced":  "True when the part or the controller came in place of the first one.",
		"waiting": "True when a controller that runs its firmware in an emulator has the number from its next start. The " +
			"machine has it already.",
		"keys": "The state keys that have the number. The machine has those of a number of no part once it was changed.",
		"places": "The properties of Redfish that show the number. One without a row of the platform shows what was captured " +
			"until the number changes.",
	},
	"NumberPlace": {
		"path":    aResource,
		"pointer": aPointer,
		"name":    "The name of the number in `machine-identity` at this resource. Not here when it has none there.",
	},
	"PCILayout": {
		"computer":  aComputer,
		"functions": "The PCI functions, by address.",
	},
	"PCIFunction": {
		"address":   "The address, as domain, bus, device and function in hex.",
		"component": "The part that it is of. Not here when that is not known.",
		"parent":    "The address of the bridge that it is behind. Not here when it is behind none, or that is not known.",
		"root":      "The root bus that it is below. Not here when it has a parent, or that is not known.",
		"bus":       "For a bridge, the number of the bus on its far side.",
		"class":     "The class code, in hex.",
		"id":        "The numbers of the vendor and the device, in hex.",
		"behind":    "The addresses of the functions that have this one for their parent.",
	},
	"RedfishPlace": {
		"controller": aController,
		"path":       aResource,
		"pointer":    aPointer,
		"key":        aStateKey,
		"owner":      anOwner,
	},
	"IPMISensor": {
		"controller": aController,
		"sensor":     "The number of the sensor.",
		"lun":        "The logical unit that the sensor is at. Not here for 0.",
		"name":       "The name of the sensor. Not here when it has none.",
		"key":        aStateKey,
		"owner":      anOwner,
	},
	"Numbers": {
		"parts": "The numbers of parts by the part, each by its name: `serial`, `part-number`, `uuid`, `guid`, and " +
			"`mac.` and `guid.` with the name of a port.",
		"resources": "The numbers that Redfish resources show, by the path of the resource, each by its name: `mac`, " +
			"`serial`, `part-number` and `uuid`.",
		"waiting": "The names of the numbers that a controller which runs its firmware in an emulator gets at its next start, " +
			"by the controller and the path of the resource. Not here when none waits. In a request it states nothing.",
	},
	"MachineState": {
		"life":               aLife,
		"now":                aNow,
		"seq":                aSeq,
		"state":              "Every key that the machine has.",
		"structureDigest":    aStructureDigest,
		"presentationDigest": aPresentationDigest,
	},
	"MachineChanges": {
		"structureDigest": aStructureDigest, "presentationDigest": aPresentationDigest,
		"changes": "The changes, oldest first.",
		"life":    aLife,
		"now":     aNow,
		"seed":    "The seed of the node. Another than before says that this is another run. " + noSeed,
		"mark": "A short text that differs whenever the run of the node, its life or `runValidity` does. Give it to the " +
			"next call that waits as `mark`.",
		"seq":  aSeq,
		"more": "True when there are later changes than `seq`, for which this answer had no room.",
		"runValidity": "What has gone wrong in the run so far: the members of these names of the `runValidity` of " +
			"`status`.",
		"whole": "False when some of the changes asked for are not kept or never were, or when more than 4096 changed at " +
			"the next instant. Read `machine` again then, and go on from its `seq`.",
	},
	"MachineValue": {"key": aStateKey, "validity": aValidity, "value": "The value. Not here when it cannot be read."},
	"Mistake": {"locations": "Where in the question.", "message": "What is wrong, for people. It may be another text in " +
		"the next release."},
	"MistakeLocation": {"column": "The column, from 1.", "line": "The line, from 1."},
	"Mode":            {"run": "`L0` for a modelled machine, `R-replay` for a capture that is played back."},
	"NewBytesFault": {
		"bytes": "After how many bytes of its body to cut or hold the answer. When left out, `truncate` sends none, " +
			"and `hang` holds the request before the controller sees it.",
		"count":  aFaultCount,
		"kind":   "`truncate` cuts the answer short, `hang` holds it and never ends it.",
		"method": aFaultMethod, "path": aFaultPath, "probability": aProbability, "window": aWindow,
	},
	"NewIPMIBytesFault": {
		"bytes":   "After how many bytes of its data to cut the answer. None when left out.",
		"command": aCommand, "count": aFaultCount,
		"kind":  "`ipmi-truncate` cuts the answer short.",
		"netFn": aNetFn, "probability": aProbability, "window": aWindow,
	},
	"NewIPMICodeFault": {
		"code": "The completion code to answer with.", "command": aCommand, "count": aFaultCount,
		"kind":  "`ipmi-code` answers with a completion code, and the request is not carried out.",
		"netFn": aNetFn, "probability": aProbability, "window": aWindow,
	},
	"NewIPMILatencyFault": {
		"command": aCommand, "count": aFaultCount, "delay": "How long to hold the request, up to `24h`.",
		"kind":  "`ipmi-latency` holds the request, which is then carried out and answered.",
		"netFn": aNetFn, "probability": aProbability, "window": aWindow,
	},
	"NewIPMIPlainFault": {
		"command": aCommand, "count": aFaultCount,
		"kind": "`ipmi-drop` carries the request out and loses the answer, `ipmi-expire` ends its session and does " +
			"not answer.",
		"netFn": aNetFn, "probability": aProbability, "window": aWindow,
	},
	"NewLatencyFault": {
		"count": aFaultCount, "delay": "How long to hold the request, up to `24h`.",
		"kind":   "`latency` holds the request, which is then answered.",
		"method": aFaultMethod, "path": aFaultPath, "probability": aProbability, "window": aWindow,
	},
	"NewPlainFault": {
		"count": aFaultCount,
		"kind": "`reset` resets the connection, `tls` sends what no TLS client can read, `expire` ends the session " +
			"of the request and then answers it, `stale-etag` answers with an ETag of another body.",
		"method": aFaultMethod, "path": aFaultPath, "probability": aProbability, "window": aWindow,
	},
	"NewStatusFault": {
		"body": "`error` for an error of the controller's own form, `empty` for none, `given` for the one in " +
			"`given`. `error` when left out.",
		"count":       aFaultCount,
		"given":       "The body to answer with, up to 4096 bytes. It goes with a `body` of `given`.",
		"kind":        "`status` gives another answer, and the controller does not see the request.",
		"method":      aFaultMethod,
		"path":        aFaultPath,
		"probability": aProbability,
		"retryAfter":  "The `Retry-After` header to send, in seconds or as an HTTP date. None when left out.",
		"status":      "The HTTP status to answer with. 204, 205 and 304 need a `body` of `empty`.",
		"window":      aWindow,
	},
	"NewWindow": {
		"after": "How long from now it begins. At once when left out.",
		"for":   "How long it lasts from there. With no end when left out.",
	},
	"OSResponseDelays": {"computer": aComputer, "delay": "How long the OS takes to shut down, over `0s` and up to " +
		"`24h`.", "response": "`delays` shuts down after the delay."},
	"OSResponsePlain": {"computer": aComputer, "response": "`honours` shuts down when it is asked to, `ignores` does " +
		"not."},
	"Offset": {"by": "The amount to add, as a decimal number in a text. It can be " +
		"negative.", "signal": aSignal},
	"PartLink": {"component": aComponent, "width": aWidth},
	"Moment":   {"life": aLife, "now": aNow, "seq": aSeq},
	"Pin": {
		"at": "When it was set.", "controller": aController, "metricId": aMetric, "metricProperty": aMetricValue,
		"path": aResource, "pointer": aPointer, "value": "The value that it shows. " +
			"`null` for a token that may only read, as a client can have written it.",
	},
	"PinTargetByMetric":  {"controller": aController, "metricId": aMetric, "metricProperty": aMetricValue, "path": aResource},
	"PinTargetByPointer": {"controller": aController, "path": aResource, "pointer": aPointer},
	"Placed": {
		"from":  "`start` for a value that was given as the node started, `capture` for the captured one.",
		"name":  "The name of the place in the platform, such as a slot of a rack.",
		"value": "The value that the node shows there.",
	},
	"PortLink": {"computer": aComputer, "port": aPort, "up": aUp},
	"Question": {
		"extensions":    "What a client says beside that. Nothing is done with it.",
		"operationName": "The operation to answer, where the question has several.",
		"query":         "The question, in the language of GraphQL.",
		"variables":     "The values of the variables of the question, by name.",
	},
	"Reason": {
		"reason":   "The reason, as one of the words that the call lists.",
		"part":     "The part whose number the refusal is about. Only `machine-identity` gives it, and the two below.",
		"resource": "The resource whose number it is about.",
		"name":     "The name of that number.",
		"at":       "Where in the alarm the refusal is, as a JSON pointer. Only the acts on alarms give it, and the one below.",
		"why":      "What is wrong there, in words that quote nothing of it.",
	},
	"RefuseUpdate": {
		"component": anUpdatePart, "controller": anUpdateCtl, "count": aCountOfOne,
		"form": "The name of the refusal to give, one that a controller set has.", "window": aWindow,
	},
	"Replace": {
		"component": aComponent,
		"identity": "What else tells the new part from others, such as a MAC address, by its name in the machine. The " +
			"node makes up what is not here, but for `part-number`, which stays.",
		"resources": "The numbers that the new controller brings at resources of its own, such as the MAC address of its " +
			"interface, by the path of the resource and the name of the number, as `machine-identity-read` gives them. " +
			"The node makes up those that are not here. Only for a part that is a controller.",
		"serial": "The serial number of the new part. The node makes one up where it is not here, in the form of the old " +
			"part's, and `machine-changes` tells it.",
	},
	"ReportRefresh": {"controller": aController, "refresh": "`stopped` to stop the reports, `running` to run them."},
	"Request": {
		"at":     whenCame,
		"auth":   "How the client said who it is: `none`, `basic`, `token` or `other`. Empty for IPMI.",
		"done":   whenDone,
		"fault":  "The kind of the protocol fault that applied. Not here when none did.",
		"ipmi":   "The request, where it came over IPMI. The members of HTTP are then empty.",
		"method": "The HTTP method.",
		"path":   "The path.",
		"pinned": "True where a pin changed the answer, or the request set the value of one.",
		"query":  "The query, as it was sent.",
		"status": "The HTTP status of the answer. 0 when there was none.",
	},
	"RunValidity": {
		"dark": "The controllers that the bundle before had and this one has not. The node keeps their " +
			"state.",
		"divergences":         "Where the node is known to answer otherwise than the platform would.",
		"exposure":            "True when this API can be reached from outside the computer that the node runs on.",
		"failures":            "What failed in the simulator itself.",
		"fixtures":            "The capture that each controller set was taken from.",
		"ipmiRequestsDropped": "How many requests over IPMI the list has lost to newer ones.",
		"mode":                "How the node makes its answers.",
		"pins":                "The values that are pinned.",
		"placement":           "What the node shows of where the machine stands.",
		"requestsDropped":     "How many requests over Redfish the list has lost to newer ones.",
		"scheduleFailed":      "How many scheduled acts were refused or could not be made.",
		"solCharactersLost":   "How many characters of a serial console over IPMI reached no client that said so.",
		"source":              "The values in use that no capture gave, and where each is from.",
		"uncalibrated":        "The limits of controllers that no capture measured.",
		"unknown": "How many answers of the capture no family of the roost knows. The node serves them as " +
			"the BMC's.",
		"unmodelledUnlisted": "How many more writes the node could not do than `unmodelledWrite` has room for.",
		"unmodelledWrite":    "The writes of clients that the model cannot do, and refused.",
		"unvalidated":        "The controllers that run on no profile made for their firmware.",
		"warnings":           "What else to know, in words.",
	},
	"Scale": {"scale": "How many seconds are to pass on the node's clock in a real one: 0, or from 0.001 to 1000."},
	"Schedule": {
		"dropped": "How many that are over were forgotten to make room.",
		"entries": "The acts, by when they are due and then by id.",
		"now":     aNow,
	},
	"ScheduleAdded": {"due": "When the act is due.", "id": anID},
	"ScheduleEntry": {
		"act":    "The operation id of the act.",
		"at":     "When it was made. Not here before that.",
		"body":   "The body that it is made with.",
		"due":    "When it is due.",
		"id":     anID,
		"reason": "The reason that the act was refused with. Not here when it gave none.",
		"state": "`pending` before it is made, `fired` when it was done, `failed` when it was refused or could not be " +
			"done, `cancelled` when it was cleared.",
		"status": "The HTTP status that the act was answered with. Not here before that.",
	},
	"SessionTimeout": {"seconds": "The time without a request, in seconds, over 0."},
	"SetPinByMetric": {
		"controller": aController, "metricId": aMetric, "metricProperty": aMetricValue, "path": aResource, "value": aPinned,
	},
	"SetPinByPointer": {"controller": aController, "path": aResource, "pointer": aPointer, "value": aPinned},
	"SetSurface": {
		"controller": aController,
		"for": "How long it stays so, over `0s` and up to `24h`. Not with `up` or `restarting`. Until it is set " +
			"again when left out.",
		"state": "`up` answers, `stuck` lets requests wait, `crashed` is gone until it is set `up`, `restarting` " +
			"is gone and comes up by itself, `stale` answers reads from a copy made now.",
		"surface": "`redfish` or `ipmi`.",
	},
	"Signal": {"signal": aSignal},
	"Sourced": {
		"controller": aController, "from": "Where the value is from, such as `manual` or `provisional`.",
		"name": "What the value is of.", "value": "The value.",
	},
	"StallUpdate": {
		"component": anUpdatePart, "controller": anUpdateCtl, "count": aCountOfOne,
		"phase": "The phase to hold the updates in.", "window": aWindow,
	},
	"Emulated": {
		"controller": aController, "emulator": "The version of the emulator, such as `11.2.0`.",
		"image": "The SHA-256 of the firmware image, in hex.",
		"level": "The firmware level that the image is run as, which chose its recipe in the emulation file.",
	},
	"Status": {
		"captures":      "The captures of the roost that the node has served.",
		"desync":        "Where controllers are out of step with the machine. Not here when none can be.",
		"emulated":      "The controllers that run their firmware's own image in an emulator. Not here when all are simulated.",
		"roostDigest":   "The digest of the roost that the node was started from. Not here when there was none.",
		"roostRevision": "The revision of the roost, as the node was told it. Not here when it was not.",
		"runValidity":   "What the answers of the node are worth.",
		"seed": "What the node draws all its chances from, in hex. The same seed gives the same draws. Not " +
			"here for a token that may only read, as the tokens of sessions over Redfish are drawn from it too.",
		"surfaces": "The state of each surface that can fail by itself.",
		"updates":  "Counts of the firmware updates. Not here when all are 0.",
	},
	"SurfaceStatus": {
		"by": "What put it in the state: `act` for `surface-set`, `trigger` for a rule of the controller set, " +
			"`load` for too many requests. Not here when nothing did.",
		"controller": aController,
		"since":      "When it came to the state.",
		"state":      "The state. Beside those of `surface-set`, a load can make it `slow`, `refusing` or `silent`.",
		"surface":    "`redfish` or `ipmi`.",
		"trigger":    "Which rule of the controller set it was, by its place there. Only with a `by` of `trigger`.",
		"until":      "When the state ends by itself. Not here when it does not.",
	},
	"TakeSnapshot": {"name": "The name to keep it under."},
	"Uncalibrated": {"controller": aController, "values": "The names of the limits."},
	"Unmodelled": {
		"count": "How many times it came.", "method": "The HTTP method.", "path": "The path.",
		"property": "The member of the body that the model cannot set. Empty for an upload.",
	},
	"Unvalidated": {
		"controller": "The name of the controller, or `node` for the machine as a whole.",
		"key":        "The firmware that no profile is for.",
		"why":        "Why, and what it runs on.",
	},
	"Unanswered": {
		"errors": "Why there is no answer, as GraphQL has it, ten at most.",
		"reason": "The reason, as one of the words that the call lists, or a word for the status.",
	},
	"UpdateCounts": {
		"interrupted": "How many were cut off.", "refused": "How many were refused.", "running": "How many are under " +
			"way.",
		"unmapped": "How many were taken with an image that nothing names.",
	},
	"UpdateExpectation": {"id": anID, "refuse": "The refusal that the image meets.", "sets": aSets, "sha256": "The " +
		"SHA-256 digest of the image, in hex."},
	"UpdateOutcome": {
		"component": aComponent, "firmware": aFirmware,
		"result": "`fallback` for a part that kept its other image, `recovery` for one that answers only as its " +
			"recovery does, `dark` for one that is dead.",
	},
	"UpdateRun": {
		"by": "What refused it: `act` for `update-refuse`, `image` for what the image is said to be, or for one that " +
			"nothing names, `steps` for " +
			"the firmware steps of the platform. Not here when it was another cause, or none.",
		"controller": aController,
		"ended":      "When it was over. Not here before that.",
		"id":         "The number of the update.",
		"outcome":    "What an apply that was cut off left behind.",
		"phase":      "How far it is, or was when it ended.",
		"sets":       aSets,
		"sha256":     "The SHA-256 digest of the image, in hex. Not here before all of it came.",
		"stalled":    "True while a stall holds it.",
		"started":    "When it began.",
		"state":      "Where it stands: under way, or how it ended.",
		"target": "How the client sent the image: `push` as a body, `multipart` as a form, `simple-update` as a " +
			"place to fetch it from.",
		"task":     "The task that the controller shows for it. Not here when it shows none.",
		"unmapped": "True where nothing said what the image is. It then set no version.",
	},
	"Updates": {
		"armed":    "The refusals that are armed.",
		"dropped":  "How many that are over were forgotten to make room.",
		"expected": "The images that the node was told of.",
		"runs":     "The updates, oldest first.",
		"stalls":   "The stalls that are armed.",
	},
	"Window": {
		"after": "How long after it was added it begins. Not here when that is at once.",
		"for":   "How long it lasts from there. Not here when it has no end.",
	},
}

// withRule is texts with those of what an alarm waits for and does.
func withRule(texts map[string]string) map[string]string {
	maps.Copy(texts, map[string]string{
		"when":   "What the alarm waits for.",
		"for":    "How long that has to last, by the node's clock, up to 24 hours. At once when left out.",
		"health": "The health that it gives a part or a computer.",
		"log":    "The logs that tell of it, at most 8.",
		"set":    "The properties that have another value while it stands, at most 16.",
	})
	return texts
}
