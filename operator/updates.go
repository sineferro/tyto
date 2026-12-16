// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/tyto/controller"
)

// expectBody is what an image is, by the SHA-256 of its bytes: the versions it sets by firmware key, or the refusal it is
// refused with; exactly one of the two.
type expectBody struct {
	SHA256 string            `json:"sha256" pattern:"^[0-9a-f]{64}$"`
	Sets   map[string]string `json:"sets,omitempty" minProperties:"1" maxProperties:"64"`
	Refuse string            `json:"refuse,omitempty" minLength:"1" maxLength:"128"`
}

// refuseBody is the refusal an act arms: the form it refuses in, the controller and the component an update must be of, where
// given, the updates it applies to, 1 where no count is given and 0 for no limit, and when it applies, as a fault's window does.
type refuseBody struct {
	Form       string      `json:"form" minLength:"1" maxLength:"128"`
	Controller string      `json:"controller,omitempty" minLength:"1" maxLength:"128"`
	Component  string      `json:"component,omitempty" minLength:"1" maxLength:"128"`
	Count      *int        `json:"count,omitempty" minimum:"0"`
	Window     *windowBody `json:"window,omitempty"`
}

// stallBody is the stall an act arms: the phase it holds an update in, and the updates it applies to, as a refusal's.
type stallBody struct {
	Phase      string      `json:"phase" enum:"transfer,verify,apply,activate"`
	Controller string      `json:"controller,omitempty" minLength:"1" maxLength:"128"`
	Component  string      `json:"component,omitempty" minLength:"1" maxLength:"128"`
	Count      *int        `json:"count,omitempty" minimum:"0"`
	Window     *windowBody `json:"window,omitempty"`
}

// expectedBody is the answer to an expectation: the id it is cleared by.
type expectedBody struct {
	ID int `json:"id"`
}

// updatesOf is the status member of u: how many updates run, were refused or were taken with no version set. It is
// none where nothing is counted.
func updatesOf(u Updates) *controller.UpdateCounts {
	if u == nil {
		return nil
	}
	if c := u.Counts(); c != (controller.UpdateCounts{}) {
		return &c
	}
	return nil
}

func (bl *builder) updates() {
	u := bl.b.Updates
	if u == nil {
		return
	}
	add(bl, get("updates"), 0, func(context.Context, *struct{}) (*reply[controller.UpdateReport], error) {
		return &reply[controller.UpdateReport]{u.Report()}, nil
	})
	add(bl, huma.Operation{Method: http.MethodPost, Path: "update/expect"}, maxActBytes,
		func(_ context.Context, in *named[expectBody]) (*reply[expectedBody], error) {
			b := in.Body
			if (len(b.Sets) == 0) == (b.Refuse == "") {
				return nil, ErrBody
			}
			id, err := u.Expect(controller.Expectation{SHA256: b.SHA256, Sets: b.Sets, Refuse: b.Refuse})
			if err != nil {
				return nil, err
			}
			return &reply[expectedBody]{expectedBody{id}}, nil
		})
	add(bl, huma.Operation{Method: http.MethodPost, Path: "update/refuse"}, maxActBytes,
		func(_ context.Context, in *named[refuseBody]) (*reply[armedBody], error) {
			b := in.Body
			n, after, span, err := armShape(b.Count, b.Window)
			if err != nil {
				return nil, err
			}
			id, err := u.Refuse(controller.Arming{Form: b.Form, Controller: b.Controller, Component: b.Component, Count: n,
				After: after, For: span})
			if err != nil {
				return nil, err
			}
			return &reply[armedBody]{armedBody{id}}, nil
		})
	add(bl, huma.Operation{Method: http.MethodPost, Path: "update/refuse/clear", DefaultStatus: 204}, maxActBytes,
		func(_ context.Context, in *named[clearBody]) (*ack, error) {
			switch {
			case in.Body.All != nil:
				return nil, u.ClearRefuses()
			case in.Body.ID != nil:
				return nil, u.ClearRefuse(*in.Body.ID)
			}
			return nil, ErrBody
		})
	add(bl, huma.Operation{Method: http.MethodPost, Path: "update/stall"}, maxActBytes,
		func(_ context.Context, in *named[stallBody]) (*reply[armedBody], error) {
			b := in.Body
			n, after, span, err := armShape(b.Count, b.Window)
			if err != nil {
				return nil, err
			}
			id, err := u.Stall(controller.Stalling{Phase: b.Phase, Controller: b.Controller, Component: b.Component, Count: n,
				After: after, For: span})
			if err != nil {
				return nil, err
			}
			return &reply[armedBody]{armedBody{id}}, nil
		})
	add(bl, huma.Operation{Method: http.MethodPost, Path: "update/stall/clear", DefaultStatus: 204}, maxActBytes,
		func(_ context.Context, in *named[clearBody]) (*ack, error) {
			switch {
			case in.Body.All != nil:
				return nil, u.ClearStalls()
			case in.Body.ID != nil:
				return nil, u.ClearStall(*in.Body.ID)
			}
			return nil, ErrBody
		})
	add(bl, huma.Operation{Method: http.MethodPost, Path: "update/expect/clear", DefaultStatus: 204}, maxActBytes,
		func(_ context.Context, in *named[clearBody]) (*ack, error) {
			switch {
			case in.Body.All != nil:
				return nil, u.ClearExpects()
			case in.Body.ID != nil:
				return nil, u.ClearExpect(*in.Body.ID)
			}
			return nil, ErrBody
		})
}
