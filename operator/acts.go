// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/nodeapi"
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
		// Serial may be left out, and is then made up.
		Serial string `json:"serial,omitempty" minLength:"1"`
		// Identity is what else is stated of the new part, by the name of the machine's key after the part.
		Identity map[string]string `json:"identity,omitempty" minProperties:"1" maxProperties:"64"`
		// Resources are numbers of a controller that its resources show and no row gives the part, as in Numbers.
		Resources map[string]map[string]string `json:"resources,omitempty" minProperties:"1" maxProperties:"64"`
	}
	baselineBody struct {
		Again bool `json:"again,omitempty"`
	}
	firmwareBody struct {
		Component string `json:"component" minLength:"1"`
		Firmware  string `json:"firmware" minLength:"1"`
		Slot      string `json:"slot" minLength:"1"`
		Version   string `json:"version" minLength:"1"`
	}
	chooseBody struct {
		Component string `json:"component" minLength:"1"`
		Choice    string `json:"choice" minLength:"1"`
		Slot      string `json:"slot" minLength:"1"`
		Value     string `json:"value" minLength:"1"`
	}
	// An image that has arrived for a computer, by the versions that it sets.
	installBody struct {
		Computer string         `json:"computer" minLength:"1"`
		Images   []installImage `json:"images" minItems:"1" nullable:"false"`
	}
	installImage struct {
		Component string `json:"component" minLength:"1"`
		Firmware  string `json:"firmware" minLength:"1"`
		Version   string `json:"version" minLength:"1"`
	}
	holdBody struct {
		Signal string `json:"signal" minLength:"1"`
		Value  string `json:"value" minLength:"1"`
	}
	// inputBody without a value takes back the one that the signal was given.
	inputBody struct {
		Signal string `json:"signal" minLength:"1"`
		Value  string `json:"value,omitempty" minLength:"1"`
	}
	inputsBody struct {
		Inputs []inputBody `json:"inputs" minItems:"1" nullable:"false"`
	}
	signalBody struct {
		Signal string `json:"signal" minLength:"1"`
	}
	offsetBody struct {
		Signal string `json:"signal" minLength:"1"`
		By     string `json:"by" minLength:"1"`
	}
	// linkBody is a link: a part's and the width it trains at, or that of a computer's network port and whether it is up. Its
	// schema is one of the two shapes below it.
	linkBody struct {
		Component string `json:"component"`
		Width     int    `json:"width"`
		Computer  string `json:"computer"`
		Port      string `json:"port"`
		Up        bool   `json:"up"`
	}
	partLink struct {
		Component string `json:"component" minLength:"1"`
		Width     int    `json:"width" minimum:"0" maximum:"64"`
	}
	portLink struct {
		Computer string `json:"computer" minLength:"1"`
		Port     string `json:"port" minLength:"1"`
		Up       bool   `json:"up"`
	}
	linksBody struct {
		Links []linkBody `json:"links" minItems:"1" nullable:"false"`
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
	return faultsOf(s, append(slices.Clone(machine.HostFaults), statekey.FaultApplyFails))
}

func (linksBody) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["links"].MaxItems = new(nodeapi.MaxLinks)
	return s
}

func (inputsBody) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["inputs"].MaxItems = new(nodeapi.MaxInputs)
	return s
}

func faultsOf(s *huma.Schema, faults []string) *huma.Schema {
	s.Properties["fault"].Enum = words2any(faults)
	return s
}

func (linkBody) Schema(r huma.Registry) *huma.Schema {
	return oneOf(r, reflect.TypeFor[partLink](), reflect.TypeFor[portLink]())
}

func (b linkBody) act() machine.Act {
	if b.Port != "" {
		return machine.PortLink{Computer: b.Computer, Port: b.Port, Down: !b.Up}
	}
	return machine.Link{Component: b.Component, Width: b.Width}
}

func (b linksBody) act() machine.Act {
	var all machine.Links
	for _, l := range b.Links {
		switch a := l.act().(type) {
		case machine.Link:
			all.Links = append(all.Links, a)
		case machine.PortLink:
			all.Ports = append(all.Ports, a)
		}
	}
	return all
}

func (b inputBody) act() machine.Act { return machine.SetInput{Quantity: b.Signal, Text: b.Value} }

func (b inputsBody) act() machine.Act {
	all := machine.SetInputs{Inputs: make([]machine.SetInput, len(b.Inputs))}
	for i, in := range b.Inputs {
		all.Inputs[i] = machine.SetInput{Quantity: in.Signal, Text: in.Value}
	}
	return all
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
func act[B any](bl *builder, name string, of func(B) machine.Act) { actOf(bl, name, maxActBytes, of) }

// actOf is act for a body of max bytes.
func actOf[B any](bl *builder, name string, max int64, of func(B) machine.Act) {
	if bl.b.Act == nil {
		return
	}
	add(bl, post("machine/"+name), max, func(_ context.Context, in *named[B]) (*ack, error) {
		return nil, Carried(bl.b.Act(of(in.Body)))
	})
}

// replace is the act of a new part, which the node may have to make numbers up for first.
func (bl *builder) replace() {
	if bl.b.Replace == nil {
		return
	}
	add(bl, post("machine/replace"), maxActBytes, func(_ context.Context, in *named[replaceBody]) (*ack, error) {
		b := in.Body
		for _, numbers := range b.Resources {
			if len(numbers) == 0 {
				return nil, ErrBody
			}
		}
		r := machine.Replace{Component: b.Component, Serial: b.Serial}
		for name, text := range b.Identity {
			if r.Identity == nil {
				r.Identity = map[statekey.Key]string{}
			}
			r.Identity[statekey.Quantity(b.Component+"."+name)] = text
		}
		return nil, bl.b.Replace(r, b.Resources)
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
	bl.replace()
	act(bl, "baseline", func(b baselineBody) machine.Act { return machine.Baseline{Again: b.Again} })
	act(bl, "firmware", func(b firmwareBody) machine.Act {
		return machine.WriteSlot{Component: b.Component, Firmware: b.Firmware, Slot: b.Slot, Version: b.Version}
	})
	act(bl, "choose", func(b chooseBody) machine.Act {
		return machine.Choose{Component: b.Component, Choice: b.Choice, Slot: b.Slot, Value: b.Value}
	})
	act(bl, "install", func(b installBody) machine.Act {
		out := machine.Install{Computer: b.Computer}
		for _, im := range b.Images {
			out.Images = append(out.Images, machine.InstallImage(im))
		}
		return out
	})
	act(bl, "hold", func(b holdBody) machine.Act { return machine.SetSignal{Quantity: b.Signal, Text: b.Value} })
	act(bl, "input", inputBody.act)
	actOf(bl, "inputs", nodeapi.MaxInputsBody, inputsBody.act)
	act(bl, "release", func(b signalBody) machine.Act { return machine.SetSignal{Quantity: b.Signal} })
	act(bl, "freeze", func(b signalBody) machine.Act { return machine.Freeze{Quantity: b.Signal} })
	act(bl, "offset", func(b offsetBody) machine.Act { return machine.Offset{Quantity: b.Signal, By: b.By} })
	act(bl, "remove", func(b componentBody) machine.Act {
		return machine.Fault{Target: b.Component, Name: statekey.FaultAbsent}
	})
	act(bl, "misseat", func(b componentBody) machine.Act { return machine.Misseat{Component: b.Component} })
	act(bl, "link", linkBody.act)
	actOf(bl, "links", nodeapi.MaxLinksBody, linksBody.act)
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
}
