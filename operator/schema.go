// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"fmt"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/sineferro/libhootl/api/gqlguard"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/controller/pins"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

// names are the names of the schemas of the document, one for each Go type that has one, so that a rename in Go
// never changes the document. A type missing here fails the build of the API.
var names = map[reflect.Type]string{
	reflect.TypeFor[refusal]():                    "Refusal",
	reflect.TypeFor[reasonBody]():                 "Reason",
	reflect.TypeFor[statusBody]():                 "Status",
	reflect.TypeFor[Validity]():                   "RunValidity",
	reflect.TypeFor[Mode]():                       "Mode",
	reflect.TypeFor[Unvalidated]():                "Unvalidated",
	reflect.TypeFor[pins.Pin]():                   "Pin",
	reflect.TypeFor[Sourced]():                    "Sourced",
	reflect.TypeFor[Placed]():                     "Placed",
	reflect.TypeFor[Uncalibrated]():               "Uncalibrated",
	reflect.TypeFor[Fixture]():                    "Fixture",
	reflect.TypeFor[bodies.Captured]():            "Captured",
	reflect.TypeFor[bodies.Emulated]():            "Emulated",
	reflect.TypeFor[controller.UnmodelledWrite](): "Unmodelled",
	reflect.TypeFor[bodies.Alarm]():               "Alarm",
	reflect.TypeFor[bodies.AlarmPart]():           "AlarmPart",
	reflect.TypeFor[bodies.AlarmLimit]():          "AlarmLimit",
	reflect.TypeFor[bodies.AlarmCause]():          "AlarmCause",
	reflect.TypeFor[bodies.AlarmHealth]():         "AlarmHealth",
	reflect.TypeFor[bodies.AlarmLog]():            "AlarmLog",
	reflect.TypeFor[alarmSet]():                   "AlarmProperty",
	reflect.TypeFor[setAlarmBody]():               "SetAlarm",
	reflect.TypeFor[alarmNamed]():                 "AlarmName",
	reflect.TypeFor[alarmsEnable]():               "EnableAlarms",
	reflect.TypeFor[enableByName]():               "EnableAlarm",
	reflect.TypeFor[enableAll]():                  "EnableAllAlarms",
	reflect.TypeFor[limitNumber]():                "SetLimit",
	reflect.TypeFor[limitNamed]():                 "ClearLimits",
	reflect.TypeFor[Divergence]():                 "Divergence",
	reflect.TypeFor[Failure]():                    "Failure",
	reflect.TypeFor[bodies.Wrong]():               "Wrong",
	reflect.TypeFor[controller.LogEntry]():        "Request",
	reflect.TypeFor[controller.IPMIRequest]():     "IPMIRequest",
	reflect.TypeFor[controller.IPMILogEntry]():    "IPMILogEntry",
	reflect.TypeFor[nodeapi.Clock]():              "Clock",
	reflect.TypeFor[advanceBody]():                "Advance",
	reflect.TypeFor[scaleBody]():                  "Scale",
	reflect.TypeFor[timeoutBody]():                "SessionTimeout",
	reflect.TypeFor[Fault]():                      "Fault",
	reflect.TypeFor[Window]():                     "Window",
	reflect.TypeFor[faultBody]():                  "NewFault",
	reflect.TypeFor[windowBody]():                 "NewWindow",
	reflect.TypeFor[faultLatency]():               "NewLatencyFault",
	reflect.TypeFor[faultStatus]():                "NewStatusFault",
	reflect.TypeFor[faultBytes]():                 "NewBytesFault",
	reflect.TypeFor[faultPlain]():                 "NewPlainFault",
	reflect.TypeFor[ipmiLatency]():                "NewIPMILatencyFault",
	reflect.TypeFor[ipmiCode]():                   "NewIPMICodeFault",
	reflect.TypeFor[ipmiBytes]():                  "NewIPMIBytesFault",
	reflect.TypeFor[ipmiPlain]():                  "NewIPMIPlainFault",
	reflect.TypeFor[clearBody]():                  "ClearFaults",
	reflect.TypeFor[clearByID]():                  "ClearFaultsByID",
	reflect.TypeFor[clearByAll]():                 "ClearFaultsAll",
	reflect.TypeFor[pinBody]():                    "SetPin",
	reflect.TypeFor[pinPointer]():                 "SetPinByPointer",
	reflect.TypeFor[pinMetric]():                  "SetPinByMetric",
	reflect.TypeFor[targetBody]():                 "PinTarget",
	reflect.TypeFor[targetPointer]():              "PinTargetByPointer",
	reflect.TypeFor[targetMetric]():               "PinTargetByMetric",
	reflect.TypeFor[computerBody]():               "Computer",
	reflect.TypeFor[feedBody]():                   "Feed",
	reflect.TypeFor[componentBody]():              "Component",
	reflect.TypeFor[replaceBody]():                "Replace",
	reflect.TypeFor[nodeapi.Numbers]():            "Numbers",
	reflect.TypeFor[firmwareBody]():               "Firmware",
	reflect.TypeFor[chooseBody]():                 "Choose",
	reflect.TypeFor[installBody]():                "Install",
	reflect.TypeFor[installImage]():               "InstallImage",
	reflect.TypeFor[holdBody]():                   "Hold",
	reflect.TypeFor[inputBody]():                  "Input",
	reflect.TypeFor[inputsBody]():                 "Inputs",
	reflect.TypeFor[signalBody]():                 "Signal",
	reflect.TypeFor[offsetBody]():                 "Offset",
	reflect.TypeFor[linkBody]():                   "Link",
	reflect.TypeFor[partLink]():                   "PartLink",
	reflect.TypeFor[portLink]():                   "PortLink",
	reflect.TypeFor[linksBody]():                  "Links",
	reflect.TypeFor[conditionBody]():              "Condition",
	reflect.TypeFor[baselineBody]():               "Baseline",
	reflect.TypeFor[cableBody]():                  "Cable",
	reflect.TypeFor[hostFaultBody]():              "HostFault",
	reflect.TypeFor[hostClearBody]():              "HostFaultClear",
	reflect.TypeFor[controllerBody]():             "Controller",
	reflect.TypeFor[reportsBody]():                "ReportRefresh",
	reflect.TypeFor[logBody]():                    "AppendLog",
	reflect.TypeFor[applyFailsBody]():             "ApplyFails",
	reflect.TypeFor[consoleWriteBody]():           "ConsoleWrite",
	reflect.TypeFor[typedBody]():                  "ConsoleTyped",
	reflect.TypeFor[levelBody]():                  "Level",
	reflect.TypeFor[takeBody]():                   "TakeSnapshot",
	reflect.TypeFor[osBody]():                     "OSResponse",
	reflect.TypeFor[osPlain]():                    "OSResponsePlain",
	reflect.TypeFor[desyncStatus]():               "Desync",
	reflect.TypeFor[belief.Report]():              "DesyncController",
	reflect.TypeFor[belief.Armed]():               "DesyncArmed",
	reflect.TypeFor[belief.Window]():              "ArmWindow",
	reflect.TypeFor[belief.Deferred]():            "DesyncDeferred",
	reflect.TypeFor[belief.Differ]():              "DesyncDiffer",
	reflect.TypeFor[belief.Cause]():               "DesyncCause",
	reflect.TypeFor[belief.Refusal]():             "DesyncRefusal",
	reflect.TypeFor[armBody]():                    "ArmDesync",
	reflect.TypeFor[symptomBody]():                "AttestationSymptom",
	reflect.TypeFor[rootBody]():                   "AttestationRoot",
	reflect.TypeFor[armedBody]():                  "ArmID",
	reflect.TypeFor[osDelays]():                   "OSResponseDelays",
	reflect.TypeFor[expectBody]():                 "ExpectImage",
	reflect.TypeFor[expectedBody]():               "ExpectedImage",
	reflect.TypeFor[refuseBody]():                 "RefuseUpdate",
	reflect.TypeFor[stallBody]():                  "StallUpdate",
	reflect.TypeFor[update.ArmedRefusal]():        "ArmedRefusal",
	reflect.TypeFor[update.ArmedStall]():          "ArmedStall",
	reflect.TypeFor[update.Report]():              "Updates",
	reflect.TypeFor[update.Expectation]():         "UpdateExpectation",
	reflect.TypeFor[update.Run]():                 "UpdateRun",
	reflect.TypeFor[update.Outcome]():             "UpdateOutcome",
	reflect.TypeFor[update.Counts]():              "UpdateCounts",
	reflect.TypeFor[Surface]():                    "SurfaceStatus",
	reflect.TypeFor[surfaceBody]():                "SetSurface",
	reflect.TypeFor[bodies.Schedule]():            "Schedule",
	reflect.TypeFor[scheduleEntry]():              "ScheduleEntry",
	reflect.TypeFor[scheduleBody]():               "AddSchedule",
	reflect.TypeFor[bodies.ScheduleAdded]():       "ScheduleAdded",
	reflect.TypeFor[ComputerPower]():              "ComputerPower",
	reflect.TypeFor[bodies.MachineState]():        "MachineState",
	reflect.TypeFor[bodies.MachineValue]():        "MachineValue",
	reflect.TypeFor[bodies.MachineChanges]():      "MachineChanges",
	reflect.TypeFor[bodies.MachineChange]():       "MachineChange",
	reflect.TypeFor[MachineStructure]():           "MachineStructure",
	reflect.TypeFor[Structure]():                  "Structure",
	reflect.TypeFor[StructureComputer]():          "StructureComputer",
	reflect.TypeFor[StructureController]():        "StructureController",
	reflect.TypeFor[StructureComponent]():         "StructureComponent",
	reflect.TypeFor[StructureChoice]():            "StructureChoice",
	reflect.TypeFor[StructureLink]():              "StructureLink",
	reflect.TypeFor[StructureSource]():            "StructureSource",
	reflect.TypeFor[StructureSignal]():            "StructureSignal",
	reflect.TypeFor[MachinePresentation]():        "MachinePresentation",
	reflect.TypeFor[PCILayout]():                  "PCILayout",
	reflect.TypeFor[PCIFunction]():                "PCIFunction",
	reflect.TypeFor[RedfishPlace]():               "RedfishPlace",
	reflect.TypeFor[IPMISensor]():                 "IPMISensor",
	reflect.TypeFor[MachineBaseline]():            "MachineBaseline",
	reflect.TypeFor[MachineNumber]():              "MachineNumber",
	reflect.TypeFor[NumberPlace]():                "NumberPlace",
	reflect.TypeFor[nodeapi.ControllerClock]():    "ControllerClock",
	reflect.TypeFor[questionBody]():               "Question",
	reflect.TypeFor[answeredBody]():               "Answered",
	reflect.TypeFor[Moment]():                     "Moment",
	reflect.TypeFor[unansweredBody]():             "Unanswered",
	reflect.TypeFor[gqlguard.Mistake]():           "Mistake",
	reflect.TypeFor[gqlguard.Location]():          "MistakeLocation",
}

func namer(t reflect.Type, _ string) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t == reflect.TypeFor[time.Time]() {
		return "" // it takes no schema of its own
	}
	n, ok := names[t]
	if !ok {
		panic(fmt.Sprintf("operator: the schema of %v has no name in the table", t))
	}
	return n
}

func (Mode) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["run"].Enum = []any{RunReplay, RunModelled}
	return s
}

func (Failure) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["kind"].Enum = []any{KindPanic, KindListen, KindHost, KindController}
	return s
}

func (Sourced) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["value"] = &huma.Schema{OneOf: []*huma.Schema{{Type: huma.TypeString},
		{Type: huma.TypeArray, Items: &huma.Schema{Type: huma.TypeString}}}}
	return s
}
