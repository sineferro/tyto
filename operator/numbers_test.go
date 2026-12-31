// SPDX-License-Identifier: BSD-3-Clause

package operator_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/operator"
)

func TestNumbers(t *testing.T) {
	t.Parallel()
	const at, bmc = "/admin/v1/machine/identity", "/redfish/v1/Managers/1/EthernetInterfaces/eth0"
	var given []nodeapi.Numbers
	var refuse error
	b := operator.Backend{
		Numbers: func() nodeapi.Numbers {
			return nodeapi.Numbers{Parts: map[string]map[string]string{"nic1": {"serial": "S-1"}}}
		},
		Renumber: func(n nodeapi.Numbers) (nodeapi.Numbers, error) {
			given = append(given, n)
			return n, refuse
		},
	}
	h := handler(secret, b)
	t.Run("the numbers are read, and given by part and by resource", func(t *testing.T) {
		if w := send(h, "GET", at, ""); w.Code != 200 || w.Body.String() != `{"parts":{"nic1":{"serial":"S-1"}}}`+"\n" {
			t.Errorf("GET = %d %q", w.Code, w.Body.String())
		}
		for body, want := range map[string]nodeapi.Numbers{
			`{"parts":{"nic1":{"mac.P1":"M-1"}},"resources":{"` + bmc + `":{"mac":"M-2"}}}`: {
				Parts:     map[string]map[string]string{"nic1": {"mac.P1": "M-1"}},
				Resources: map[string]map[string]string{bmc: {"mac": "M-2"}}},
			`{"resources":{"` + bmc + `":{"mac":"M-2"}}}`: {Resources: map[string]map[string]string{bmc: {"mac": "M-2"}}},
		} {
			given = nil
			if w := send(h, "PATCH", at, body); w.Code != 200 || !reflect.DeepEqual(given, []nodeapi.Numbers{want}) {
				t.Errorf("PATCH %s = %d, and the node was given %+v", body, w.Code, given)
			}
		}
	})
	t.Run("what waits for a controller's start is in the answer", func(t *testing.T) {
		b := b
		b.Numbers = func() nodeapi.Numbers {
			return nodeapi.Numbers{Waiting: map[string]map[string][]string{"bmc": {bmc: {"mac"}}}}
		}
		if w := send(handler(secret, b), "GET", at, ""); w.Body.String() != `{"waiting":{"bmc":{"`+bmc+`":["mac"]}}}`+"\n" {
			t.Errorf("GET = %d %q", w.Code, w.Body.String())
		}
	})
	t.Run("a body that gives no number reaches nothing", func(t *testing.T) {
		given = nil
		for _, body := range []string{`{}`, `{"parts":{}}`, `{"parts":{"nic1":{}}}`, `{"resources":{"/a":{}}}`,
			`{"waiting":{"bmc":{"/a":["mac"]}}}`, `{"parts":{"nic1":{"serial":null}}}`,
			`{"parts":{"nic1":{"serial":7}}}`, `{"nic1":{"serial":"S"}}`} {
			if got := reasonOf(t, body, send(h, "PATCH", at, body), 400); got != "bad-body" || given != nil {
				t.Errorf("%s: %q, and the node was given %v", body, got, given)
			}
		}
	})
	t.Run("a refusal says which number it is about, and never more than names", func(t *testing.T) {
		cause := operator.Invalid("invalid", errors.New("marked cause"))
		for _, c := range []struct {
			err    error
			status int
			want   string
		}{
			{operator.At(operator.NumberAt{Part: "nic1", Name: "mac.P1"}, cause), 400,
				`{"reason":"invalid","part":"nic1","name":"mac.P1"}`},
			{operator.At(operator.NumberAt{Resource: bmc, Name: "mac"}, operator.Conflict("bmc-emulated-simulated")), 409,
				`{"reason":"bmc-emulated-simulated","resource":"` + bmc + `","name":"mac"}`},
			{operator.At(operator.NumberAt{Part: `marked "part"`, Name: "marked\n"}, cause), 400, `{"reason":"invalid"}`},
			{operator.At(operator.NumberAt{Resource: "/" + strings.Repeat("a", 2000), Name: "mac"}, cause), 400,
				`{"reason":"invalid","name":"mac"}`},
		} {
			refuse = c.err
			w := send(h, "PATCH", at, `{"parts":{"nic1":{"serial":"marked"}}}`)
			if w.Code != c.status || w.Body.String() != c.want+"\n" {
				t.Errorf("the refusal is %d %q, want %d %q", w.Code, w.Body.String(), c.status, c.want)
			}
			if got := operator.Reason(w.Code, w.Body.Bytes()); !strings.Contains(c.want, `"reason":"`+got+`"`) || got == "" {
				t.Errorf("the reason of %s is %q", c.want, got)
			}
		}
	})
	t.Run("the change may be scheduled, and the read is no act", func(t *testing.T) {
		if err := operator.Check("machine-identity", []byte(`{"parts":{"nic1":{"serial":"S"}}}`)); err != nil {
			t.Error(err)
		}
		if err := operator.CheckNames("machine-identity", []string{"resources"}); err != nil {
			t.Error(err)
		}
		if err := operator.CheckNames("machine-identity", []string{"nic1"}); err == nil {
			t.Error("a part's name is no member of the body")
		}
	})
	t.Run("a node with no machine has neither", func(t *testing.T) {
		for _, method := range []string{"GET", "PATCH"} {
			refusedAs(t, method, send(handler(secret, operator.Backend{}), method, at, ""), 404)
		}
	})
}
