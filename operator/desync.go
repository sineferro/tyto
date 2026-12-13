// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/tyto/controller/belief"
)

// armBody is the desync an act arms: the effect of a controller, the attempts it applies to, 1 where no count is given
// and 0 for no limit, and when it applies, as a fault's window does.
type armBody struct {
	Controller string      `json:"controller" minLength:"1"`
	Effect     string      `json:"effect" minLength:"1"`
	Count      *int        `json:"count,omitempty" minimum:"0"`
	Window     *windowBody `json:"window,omitempty"`
}

// armedBody is the answer to an arm: the id its entry is cleared by.
type armedBody struct {
	ID int `json:"id"`
}

// desyncStatus is the status member that reports the desync of each controller that can.
type desyncStatus struct {
	Controllers []belief.Report `json:"controllers"`
}

// desyncOf is the status member of d, none where no controller can desync.
func desyncOf(d Desyncs) *desyncStatus {
	if d == nil {
		return nil
	}
	if rows := d.Report(); len(rows) > 0 {
		return &desyncStatus{rows}
	}
	return nil
}

// armShape is how many attempts an arming act applies to, 1 where no count is given and 0 for no limit, and the window it
// applies in, each member read and in range.
func armShape(count *int, w *windowBody) (n int, after, span time.Duration, err error) {
	n = 1
	if count != nil {
		n = *count
	}
	if w != nil {
		var a, f string
		if w.After != nil {
			a = *w.After
		}
		if w.For != nil {
			f = *w.For
		}
		var errA, errF error
		after, errA = duration(a)
		span, errF = duration(f)
		if errA != nil || errF != nil {
			return 0, 0, 0, ErrBody
		}
	}
	return n, after, span, nil
}

// arm is the entry b asks for, its members read and each in range.
func (b armBody) arm() (belief.Arm, error) {
	n, after, span, err := armShape(b.Count, b.Window)
	if err != nil {
		return belief.Arm{}, err
	}
	return belief.Arm{Effect: b.Effect, Count: n, After: after, For: span}, nil
}

func (bl *builder) desync() {
	d := bl.b.Desync
	if d == nil {
		return
	}
	add(bl, huma.Operation{Method: http.MethodPost, Path: "desync/arm"}, maxActBytes,
		func(_ context.Context, in *named[armBody]) (*reply[armedBody], error) {
			a, err := in.Body.arm()
			if err != nil {
				return nil, err
			}
			id, err := d.Arm(in.Body.Controller, a)
			if err != nil {
				return nil, err
			}
			return &reply[armedBody]{armedBody{id}}, nil
		})
	add(bl, huma.Operation{Method: http.MethodPost, Path: "desync/clear", DefaultStatus: 204}, maxActBytes,
		func(_ context.Context, in *named[clearBody]) (*ack, error) {
			switch {
			case in.Body.All != nil:
				d.ClearAll()
				return nil, nil
			case in.Body.ID != nil:
				return nil, d.Clear(*in.Body.ID)
			}
			return nil, ErrBody
		})
}
