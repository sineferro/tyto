// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"encoding/json"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"weak"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/operator"
)

// questionedRig is madeRig with its questions answered.
func questionedRig(t *testing.T, changes ...machines.Change) rig {
	t.Helper()
	cfg := madeRig(t, changes...)
	cfg.GraphQL = true
	return cfg
}

// graphqlAnswer is an answer to a question.
type graphqlAnswer struct {
	Data       struct{ Machine map[string]any }
	Extensions operator.Moment
}

func questionBody(t *testing.T, question string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"query": question})
	testkit.Must(t, err)
	return string(b)
}

func answerTo(t *testing.T, n *Node, question string) (a graphqlAnswer) {
	t.Helper()
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, n, 200, "POST", "/admin/v1/graphql", questionBody(t, question))), &a))
	return a
}

// ofOwner asks for whatever a part belongs to, by its name.
const ofOwner = `owner {... on Computer {computer} ... on Component {component} ... on Controller {controller}
	... on Machine {is: __typename}}`

const everyPart = `{machine {structureDigest presentationDigest
	computers {computer} controllers {controller component {component} computer {computer} from {controller}}
	components {component kind class board {component} parent {... on Computer {computer} ... on Component {component}} firmware
		choices {choice values}}
	links {component {component} width} power {source external feeds {component}} signals {signal ` + ofOwner + ` kind input}
	state {key value validity}
	pci: computers {computer functions {address component {component} root parent {address} bus class id behind {address}}}
	redfish {controller {controller} path pointer key ` + ofOwner + `}
	ipmi {controller {controller} sensor lun name key ` + ofOwner + `}
	baselineFrozen swapped: components {component replaced}
	numbers {name value baseline replaced waiting keys places {path pointer name} ` + ofOwner + `}}}`

// lean is v as JSON has it without what is null, false, 0 or empty, with the name alone for an object of one member. So a part
// that an answer leads to is the name that the plain calls give for it.
func lean(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	testkit.Must(t, err)
	var is any
	testkit.Must(t, json.Unmarshal(b, &is))
	var of func(v any) any
	of = func(v any) any {
		switch v := v.(type) {
		case []any:
			if len(v) == 0 {
				return nil
			}
			for i := range v {
				v[i] = of(v[i])
			}
		case map[string]any:
			for name, one := range v {
				if one = of(one); one == nil || one == false || one == 0. {
					delete(v, name)
				} else {
					v[name] = one
				}
			}
			for _, one := range v {
				if len(v) == 1 {
					return one
				}
			}
		case string:
			if v == "Machine" {
				return "node"
			}
		}
		return v
	}
	return of(is)
}

// unkind is numbers without the kinds of their owners, which an answer tells by the type.
func unkind(t *testing.T, numbers []operator.MachineNumber) (out []map[string]any) {
	t.Helper()
	b, err := json.Marshal(numbers)
	testkit.Must(t, err)
	testkit.Must(t, json.Unmarshal(b, &out))
	for _, x := range out {
		delete(x, "ownerKind")
	}
	return out
}

// wantAsPlain requires a question for everything to tell what the plain calls do.
func wantAsPlain(t *testing.T, n *Node, after string) {
	t.Helper()
	got, s, p := answerTo(t, n, everyPart), machineMade(t, n), machineShown(t, n)
	if want := (operator.Moment{Life: s.Life, Seq: s.Seq, Now: s.Now}); !reflect.DeepEqual(got.Extensions, want) {
		t.Errorf("%s: the answer is of %v, want %v", after, got.Extensions, want)
	}
	for name, want := range map[string]any{"structureDigest": s.StructureDigest, "presentationDigest": s.PresentationDigest,
		"computers": s.Structure.Computers, "controllers": s.Structure.Controllers, "components": s.Structure.Components,
		"links": s.Structure.Links, "power": s.Structure.Power, "signals": s.Structure.Signals, "state": s.State,
		"redfish": p.Redfish, "ipmi": p.IPMI, "numbers": unkind(t, p.Numbers), "baselineFrozen": p.Baseline.Frozen} {
		if is, want := lean(t, got.Data.Machine[name]), lean(t, want); !reflect.DeepEqual(is, want) {
			t.Errorf("%s: %s is\n%v\nand of the plain calls\n%v", after, name, is, want)
		}
	}
	var swapped []string
	for _, c := range got.Data.Machine["swapped"].([]any) {
		if c := c.(map[string]any); c["replaced"] == true {
			swapped = append(swapped, c["component"].(string))
		}
	}
	if !slices.Equal(swapped, p.Baseline.Replaced) {
		t.Errorf("%s: the parts %v came in place of others, and by the plain calls %v", after, swapped, p.Baseline.Replaced)
	}
	if len(p.PCI) > 0 {
		if is, want := lean(t, got.Data.Machine["pci"]), lean(t, p.PCI); !reflect.DeepEqual(is, want) {
			t.Errorf("%s: the functions are\n%v\nand of the plain calls\n%v", after, is, want)
		}
	}
}

func TestQuestions(t *testing.T) {
	t.Parallel()
	t.Run("the answers are those of the plain calls, before and after acts", func(t *testing.T) {
		n := modelServed(t, questionedRig(t)).n
		wantAsPlain(t, n, "at first")
		for _, act := range [][2]string{
			{"machine/firmware", `{"component":"card1","firmware":"fw","slot":"active","version":"9.9"}`},
			{"machine/input", `{"signal":"card1.load0","value":"7"}`},
			{"machine/link", `{"component":"switch1","width":0}`},
			{"machine/remove", `{"component":"riser"}`},
			{"machine/replace", `{"component":"bmc"}`},
			{"machine/baseline", `{}`},
			{"machine/ac-loss", feedA},
			{"level", `{"bundle":"b2"}`},
		} {
			adminWant(t, n, 204, "POST", "/admin/v1/"+act[0], act[1])
			wantAsPlain(t, n, act[0])
		}
	})
	t.Run("a machine with sensors, and one with a relayed controller, are told as by the plain calls", func(t *testing.T) {
		for _, name := range []string{"counted", "relay"} {
			m := machines.Named(t, name)
			cfg := modelledCfg(t, m, m.Bundles(t)[0])
			cfg.GraphQL = true
			wantAsPlain(t, modelServed(t, cfg).n, name)
		}
	})
	t.Run("an answer holds no password, no token and no address of the operator API", func(t *testing.T) {
		cfg := questionedRig(t)
		n := modelServed(t, cfg).n
		text := adminWant(t, n, 200, "POST", "/admin/v1/graphql", questionBody(t, everyPart))
		private := map[string]string{"the token": cfg.AdminToken, "the roost's directory": cfg.Roost,
			"the API's address": n.AdminAddr().String(), "the seed": machineMade(t, n).Seed}
		for what, is := range private {
			if is == "" || strings.Contains(text, is) {
				t.Errorf("the answer holds %s, or there is none", what)
			}
		}
	})
	t.Run("without GraphQL the node answers no question", func(t *testing.T) {
		n := modelServed(t, madeRig(t)).n
		body := adminWant(t, n, 404, "POST", "/admin/v1/graphql", questionBody(t, everyPart))
		if !strings.HasPrefix(body, `{"reason":"graphql-off","errors":[`) {
			t.Errorf("it is refused with %s, want graphql-off", body)
		}
	})
	t.Run("the node holds nothing of a question", func(t *testing.T) {
		n := modelServed(t, questionedRig(t)).n
		answerTo(t, n, everyPart)
		part, place := func() (weak.Pointer[operator.StructureComponent], weak.Pointer[operator.RedfishPlace]) {
			m := n.questioned()
			return weak.Make(&m.Structure.Components[0]), weak.Make(&m.Presentation().Redfish[0])
		}()
		runtime.GC()
		if part.Value() != nil || place.Value() != nil {
			t.Errorf("the node holds the structure: %t, the presentation: %t", part.Value() != nil, place.Value() != nil)
		}
		runtime.KeepAlive(n)
	})
	t.Run("each answer is of one instant while acts and moves go on", questionsOfOneInstant)
}

func questionsOfOneInstant(t *testing.T) {
	n := modelServed(t, questionedRig(t)).n
	first, start := machineShown(t, n), machineMade(t, n)
	const question = `{machine {presentationDigest computers {functions {id}}
		out: state(keys: ["f:riser.absent", "f:card1.absent"]) {key} redfish {pointer path}
		component(name: "switch1") {state(keys: ["switch1.link-width"]) {value}}
		drive: component(name: "drive1") {state(keys: ["drive1.link-width"]) {value}}}}`
	done := make(chan struct{})
	var acts, reads sync.WaitGroup
	acts.Go(func() {
		for range 40 {
			adminWant(t, n, 204, "POST", "/admin/v1/machine/remove", `{"component":"riser"}`)
			adminWant(t, n, 204, "POST", "/admin/v1/machine/reseat", `{"component":"riser"}`)
		}
	})
	acts.Go(func() {
		for i := range 10 {
			adminWant(t, n, 204, "POST", "/admin/v1/level", fmt.Sprintf(`{"bundle":"b%d"}`, 2-i%2))
		}
	})
	var mu sync.Mutex
	at := map[string]string{}
	for range 4 {
		reads.Go(func() {
			for last := false; !last; {
				select {
				case <-done:
					last = true // one read at least is after the first act
				default:
				}
				data, of, err := n.ask(t.Context(), question, "", nil) // not over HTTP, for many at each instant
				var a graphqlAnswer
				if err != nil || json.Unmarshal(data, &a.Data) != nil {
					t.Errorf("%s %v", data, err)
					return
				}
				m := a.Data.Machine
				out := len(m["out"].([]any))
				switched, drive := fmt.Sprint(m["component"]), fmt.Sprint(m["drive"])
				one := (of.Life-start.Life)%2 == 0
				if out == 1 || (out == 2) != strings.Contains(switched, "value:0") ||
					(out == 2 && one) != strings.Contains(drive, "value:0") {
					t.Errorf("at %d of life %d %d are out, the switch has %s and the drive %s", of.Seq, of.Life, out,
						switched, drive)
				}
				if shows := strings.Contains(fmt.Sprint(m["computers"]), "id:"); shows != one ||
					(m["presentationDigest"] == first.PresentationDigest) != one {
					t.Errorf("life %d has the presentation %v, and functions %t", of.Life, m["presentationDigest"], shows)
				}
				mu.Lock()
				id := fmt.Sprint(of.Life, of.Seq)
				if was, ok := at[id]; ok && was != string(data) {
					t.Errorf("two answers at %s differ", id)
				}
				at[id] = string(data)
				mu.Unlock()
			}
		})
	}
	acts.Wait()
	close(done)
	reads.Wait()
	if len(at) < 2 {
		t.Errorf("the answers saw %d instants, want several", len(at))
	}
}

// The state has the serial number of a replaced BMC by a key of its own, whether or not a resource shows it. The numbers have it
// by that key where a row binds it, and else by the place that shows it, if one does.
func TestQuestionsNumberOfReplacedBMC(t *testing.T) {
	t.Parallel()
	const own, at = "q:bmc.serial", "q:" + countedBMC + "#/SerialNumber"
	serial := func(text string) machines.Change {
		return machines.Replace(countedFile, strings.ToUpper(unitUUID)+", SerialNumber: N/A",
			strings.ToUpper(unitUUID)+", SerialNumber: "+text)
	}
	row := machines.Replace(countedSet, "stated:\n", "stated:\n  - {at: \""+countedBMC+"#/SerialNumber\", source: \""+own+"\"}\n")
	for name, c := range map[string]struct {
		changes     []machines.Change
		byOwn, byAt any
	}{
		"a row binds it":                {[]machines.Change{serial("SYN-BMC-0001"), row}, "SYN-BMC-0002", nil},
		"a place shows it":              {[]machines.Change{serial("SYN-BMC-0001")}, nil, "SYN-BMC-0002"},
		"its place holds a placeholder": {nil, nil, "N/A"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := levelRig(t, "counted", parted(c.changes...)...)
			cfg.GraphQL = true
			r := modelServed(t, cfg)
			adminWant(t, r.n, 204, "POST", replaceAt, `{"component":"bmc","serial":"SYN-BMC-0002"}`)
			value := func(v any) any {
				if v == nil {
					return nil
				}
				return map[string]any{"value": v}
			}
			got := answerTo(t, r.n, `{machine {state(keys: ["`+own+`"]) {value number {value}}
				own: number(key: "`+own+`") {value} at: number(key: "`+at+`") {value}}}`).Data.Machine
			want := map[string]any{"state": []any{map[string]any{"value": "SYN-BMC-0002", "number": value(c.byOwn)}},
				"own": value(c.byOwn), "at": value(c.byAt)}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the answer is %v, want %v", got, want)
			}
		})
	}
}
