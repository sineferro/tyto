// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/tyto/machine"
)

// Call is an operator's call on a controller, made outside every request.
type Call string

const (
	CallReset          Call = "reset"
	CallFactoryDefault Call = "factory-default"
	CallLockdown       Call = "lockdown"
	CallUnlock         Call = "unlock"
	CallReportsStop    Call = "reports-stop" // the controller's metric reports stop refreshing, saying nothing of it
	CallReportsRun     Call = "reports-run"  // they refresh again, from the next refresh due
)

// maxDelay is the longest an OS may be told to delay its answer.
const maxDelay = 24 * time.Hour

// The bodies of the acts: each member is a string that is not empty, and every one the act names is required.
type (
	computerBody struct {
		Computer string `json:"computer" minLength:"1"`
	}
	feedBody struct {
		Feed string `json:"feed" minLength:"1"`
	}
	componentBody struct {
		Component string `json:"component" minLength:"1"`
	}
	replaceBody struct {
		Component string `json:"component" minLength:"1"`
		Serial    string `json:"serial" minLength:"1"`
	}
	firmwareBody struct {
		Component string `json:"component" minLength:"1"`
		Firmware  string `json:"firmware" minLength:"1"`
		Slot      string `json:"slot" minLength:"1"`
		Version   string `json:"version" minLength:"1"`
	}
	holdBody struct {
		Signal string `json:"signal" minLength:"1"`
		Value  string `json:"value" minLength:"1"`
	}
	signalBody struct {
		Signal string `json:"signal" minLength:"1"`
	}
	offsetBody struct {
		Signal string `json:"signal" minLength:"1"`
		By     string `json:"by" minLength:"1"`
	}
	linkBody struct {
		Component string `json:"component" minLength:"1"`
		Width     int    `json:"width" minimum:"0" maximum:"64"`
	}
	cableBody struct {
		Computer string `json:"computer" minLength:"1"`
		Port     string `json:"port" minLength:"1"`
		Out      bool   `json:"out"`
	}
	conditionBody struct {
		Component string `json:"component" minLength:"1"`
		Health    string `json:"health" enum:"ok,warning,critical"`
	}
	consoleWriteBody struct {
		Computer string `json:"computer" minLength:"1"`
		Text     string `json:"text" minLength:"1"`
	}
	// What was typed to a computer, as text. Base64 is the bytes themselves where they are not UTF-8, which text cannot
	// hold.
	typedBody struct {
		Text   string `json:"text"`
		Base64 []byte `json:"base64,omitempty"`
	}
	levelBody struct {
		Bundle string `json:"bundle" minLength:"1"`
	}
	controllerBody struct {
		Controller string `json:"controller" minLength:"1"`
	}
	reportsBody struct {
		Controller string `json:"controller" minLength:"1"`
		Refresh    string `json:"refresh" enum:"stopped,running"`
	}
	logBody struct {
		Controller string `json:"controller" minLength:"1"`
		Log        string `json:"log" minLength:"1"`
		Entry      string `json:"entry" minLength:"1"`
	}
	// A failed apply of the staged settings a controller applies, armed for the next, showing the message named.
	applyFailsBody struct {
		Controller string `json:"controller" minLength:"1"`
		Message    string `json:"message" minLength:"1" maxLength:"128"`
	}
	// A host fault armed: a hung POST names the state it holds at, and no other fault names one.
	hostFaultBody struct {
		Computer string `json:"computer" minLength:"1"`
		Fault    string `json:"fault"`
		State    string `json:"state,omitempty"`
	}
	hostClearBody struct {
		Computer string `json:"computer" minLength:"1"`
		Fault    string `json:"fault"`
	}
)

func (hostFaultBody) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	return faultsOf(s, machine.HostFaults)
}

// A clear also disarms a failed apply, which its own act arms.
func (hostClearBody) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	return faultsOf(s, append(slices.Clone(machine.HostFaults), machine.FaultApplyFails))
}

func faultsOf(s *huma.Schema, faults []string) *huma.Schema {
	s.Properties["fault"].Enum = words2any(faults)
	return s
}

// refreshes are the calls a reports body's refresh makes.
var refreshes = map[string]Call{"stopped": CallReportsStop, "running": CallReportsRun}

// osBody is how an OS is told to answer: honouring or ignoring a request, or delaying it by the delay given.
type osBody struct {
	Computer string  `json:"computer"`
	Response string  `json:"response"`
	Delay    *string `json:"delay,omitempty"`
}

type (
	osPlain struct {
		Computer string `json:"computer" minLength:"1"`
		Response string `json:"response"`
	}
	osDelays struct {
		Computer string `json:"computer" minLength:"1"`
		Response string `json:"response"`
		Delay    string `json:"delay" minLength:"1"`
	}
)

func (osPlain) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["response"].Enum = words2any([]machine.Response{machine.OSHonours, machine.OSIgnores})
	return s
}

func (osDelays) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["response"].Enum = words2any([]machine.Response{machine.OSDelays})
	return s
}

// Schema is a one-of by response: a delaying OS is given its delay, and no other is.
func (osBody) Schema(r huma.Registry) *huma.Schema {
	plain, delays := r.Schema(reflect.TypeFor[osPlain](), true, ""), r.Schema(reflect.TypeFor[osDelays](), true, "")
	return &huma.Schema{OneOf: []*huma.Schema{plain, delays}, Discriminator: &huma.Discriminator{
		PropertyName: "response", Mapping: map[string]string{string(machine.OSHonours): plain.Ref,
			string(machine.OSIgnores): plain.Ref, string(machine.OSDelays): delays.Ref}}}
}

// Carried is the answer to an act: done, refused as invalid (a 400), or not carried out by the machine (a 409) for the
// constraint it names.
func Carried(r machine.Result) error {
	switch r.Outcome {
	case machine.Applied:
		return nil
	case machine.Invalid:
		return Invalid("invalid")
	}
	return Conflict(r.Constraint)
}

func post(path string) huma.Operation {
	return huma.Operation{Method: http.MethodPost, Path: path, DefaultStatus: 204}
}

// act registers a machine act of the body B, when the node has a machine.
func act[B any](bl *builder, name string, of func(B) machine.Act) {
	if bl.b.Act == nil {
		return
	}
	add(bl, post("machine/"+name), maxActBytes, func(_ context.Context, in *named[B]) (*ack, error) {
		return nil, Carried(bl.b.Act(of(in.Body)))
	})
}

func (bl *builder) acts() {
	act(bl, "button", func(b computerBody) machine.Act { return machine.Power{Computer: b.Computer, Op: machine.Button} })
	act(bl, "button-hold", func(b computerBody) machine.Act {
		return machine.Power{Computer: b.Computer, Op: machine.ButtonHold}
	})
	act(bl, "reset-button", func(b computerBody) machine.Act {
		return machine.Reset{Target: b.Computer, Class: machine.HostReset}
	})
	act(bl, "nmi-button", func(b computerBody) machine.Act { return machine.Power{Computer: b.Computer, Op: machine.NMI} })
	act(bl, "ac-loss", func(b feedBody) machine.Act { return machine.Feed{Feed: b.Feed} })
	act(bl, "ac-restore", func(b feedBody) machine.Act { return machine.Feed{Feed: b.Feed, On: true} })
	act(bl, "ac-cycle", func(b computerBody) machine.Act { return machine.Reset{Target: b.Computer, Class: machine.ACCycle} })
	act(bl, "reseat", func(b componentBody) machine.Act { return machine.Reseat{Component: b.Component} })
	act(bl, "replace", func(b replaceBody) machine.Act { return machine.Replace{Component: b.Component, Serial: b.Serial} })
	act(bl, "firmware", func(b firmwareBody) machine.Act {
		return machine.WriteSlot{Component: b.Component, Firmware: b.Firmware, Slot: b.Slot, Version: b.Version}
	})
	act(bl, "hold", func(b holdBody) machine.Act { return machine.SetSignal{Quantity: b.Signal, Text: b.Value} })
	act(bl, "input", func(b holdBody) machine.Act { return machine.SetInput{Quantity: b.Signal, Text: b.Value} })
	act(bl, "release", func(b signalBody) machine.Act { return machine.SetSignal{Quantity: b.Signal} })
	act(bl, "freeze", func(b signalBody) machine.Act { return machine.Freeze{Quantity: b.Signal} })
	act(bl, "offset", func(b offsetBody) machine.Act { return machine.Offset{Quantity: b.Signal, By: b.By} })
	act(bl, "remove", func(b componentBody) machine.Act {
		return machine.Fault{Target: b.Component, Name: machine.FaultAbsent}
	})
	act(bl, "misseat", func(b componentBody) machine.Act { return machine.Misseat{Component: b.Component} })
	act(bl, "link", func(b linkBody) machine.Act { return machine.Link{Component: b.Component, Width: b.Width} })
	act(bl, "cable", func(b cableBody) machine.Act {
		return machine.Cable{Computer: b.Computer, Port: b.Port, Out: b.Out}
	})
	act(bl, "condition", func(b conditionBody) machine.Act {
		return machine.Condition{Component: b.Component, Health: b.Health}
	})
	act(bl, "host-fault", func(b hostFaultBody) machine.Act {
		return machine.Fault{Target: b.Computer, Name: b.Fault, Arg: b.State}
	})
	act(bl, "host-clear", func(b hostClearBody) machine.Act {
		return machine.Fault{Target: b.Computer, Name: b.Fault, Clear: true}
	})
	act(bl, "console-write", func(b consoleWriteBody) machine.Act {
		return machine.ConsoleWrite{Computer: b.Computer, Text: b.Text}
	})
	if bl.b.Console != nil {
		add(bl, huma.Operation{Method: http.MethodPost, Path: "machine/console"}, maxActBytes,
			func(_ context.Context, in *named[computerBody]) (*reply[typedBody], error) {
				b, err := bl.b.Console(in.Body.Computer)
				if err != nil {
					return nil, err
				}
				out := typedBody{Text: string(b)}
				if !utf8.Valid(b) {
					out.Base64 = b
				}
				return &reply[typedBody]{out}, nil
			})
	}
	if bl.b.Act != nil {
		add(bl, post("machine/os"), maxActBytes, func(_ context.Context, in *named[osBody]) (*ack, error) {
			var d time.Duration
			if in.Body.Delay != nil {
				var err error
				if d, err = time.ParseDuration(*in.Body.Delay); err != nil || d <= 0 || d > maxDelay {
					return nil, ErrBody
				}
			}
			return nil, Carried(bl.b.Act(machine.OS{Computer: in.Body.Computer, Response: machine.Response(in.Body.Response),
				Delay: d}))
		})
	}
	if bl.b.Controller != nil {
		for name, c := range map[string]Call{"reset": CallReset, "factory-default": CallFactoryDefault,
			"lockdown": CallLockdown, "unlock": CallUnlock} {
			add(bl, post("controller/"+name), maxActBytes, func(_ context.Context, in *named[controllerBody]) (*ack, error) {
				return nil, bl.b.Controller(in.Body.Controller, c)
			})
		}
		add(bl, post("controller/reports"), maxActBytes, func(_ context.Context, in *named[reportsBody]) (*ack, error) {
			c, ok := refreshes[in.Body.Refresh]
			if !ok {
				return nil, ErrBody
			}
			return nil, bl.b.Controller(in.Body.Controller, c)
		})
		if bl.b.Log != nil {
			add(bl, post("controller/log"), maxActBytes, func(_ context.Context, in *named[logBody]) (*ack, error) {
				return nil, bl.b.Log(in.Body.Controller, in.Body.Log, in.Body.Entry)
			})
		}
		if bl.b.ApplyFails != nil {
			add(bl, post("controller/apply-fails"), maxActBytes,
				func(_ context.Context, in *named[applyFailsBody]) (*ack, error) {
					return nil, bl.b.ApplyFails(in.Body.Controller, in.Body.Message)
				})
		}
	}
	if bl.b.Level != nil {
		add(bl, post("level"), maxActBytes, func(_ context.Context, in *named[levelBody]) (*ack, error) {
			return nil, bl.b.Level(in.Body.Bundle)
		})
	}
	if bl.b.Snapshot != nil {
		op := huma.Operation{Method: http.MethodGet, Path: "snapshot", Metadata: map[string]any{"refusals": []int{
			http.StatusConflict}}, Responses: map[string]*huma.Response{"200": {Description: "The node's snapshot",
			Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{}}}}}}
		add(bl, op, 0,
			func(context.Context, *struct{}) (*huma.StreamResponse, error) {
				s, err := bl.b.Snapshot()
				if err != nil {
					return nil, err
				}
				return &huma.StreamResponse{Body: func(ctx huma.Context) {
					ctx.SetHeader("Content-Type", "application/json")
					_, _ = ctx.BodyWriter().Write(s)
					_, _ = ctx.BodyWriter().Write([]byte{'\n'})
				}}, nil
			})
	}
	if bl.b.Restore != nil {
		if bl.b.RestoreBytes <= 0 {
			panic("operator: Backend.RestoreBytes is not positive")
		}
		var restoring sync.Mutex // one restore body is held at a time
		op := post("restore")
		op.SkipValidateBody = true
		op.RequestBody = &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{
			"application/json": {Schema: &huma.Schema{}}}}
		op.Middlewares = huma.Middlewares{func(ctx huma.Context, next func(huma.Context)) {
			restoring.Lock()
			defer restoring.Unlock()
			next(ctx)
		}}
		add(bl, op, int64(bl.b.RestoreBytes), func(_ context.Context, in *struct{ RawBody []byte }) (*ack, error) {
			return nil, bl.b.Restore(in.RawBody)
		})
	}
}
