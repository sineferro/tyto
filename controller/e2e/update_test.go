// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/controllertest"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

const (
	tasks   = "/redfish/v1/TaskService/Tasks"
	taskTyp = "#Task.v1_4_3.Task"
	leak    = "SECRETMARK" // a value the client sends that no refusal may repeat
)

// The images the update rig knows by their bytes, and a digest the rig is told of for each.
var (
	imgGood  = []byte("a firmware image the catalogue names")
	imgTwo   = []byte("an image that sets two kinds of firmware")
	imgBad   = []byte("an image the catalogue refuses")
	imgOther = []byte("an image nobody names")
)

func sumOf(b []byte) [32]byte { return sha256.Sum256(b) }

func hexOf(b []byte) string { s := sumOf(b); return hex.EncodeToString(s[:]) }

// slotsOf are the pending writes of sets over a gpu and a board, in the order of their keys.
func slotsOf(sets map[string]string) []machine.WriteSlot {
	var out []machine.WriteSlot
	for _, k := range []string{"board.firmware", "gpu.firmware"} {
		if v, ok := sets[k]; ok {
			kind, _, _ := strings.Cut(k, ".")
			out = append(out, machine.WriteSlot{Component: kind + "1", Firmware: "firmware", Slot: statekey.Pending, Version: v})
		}
	}
	return out
}

var badImage = update.Refusal{Now: &profile.Refusal{Status: 422, Form: profile.Redfish, Message: "OperationNotAllowed"}}

// updated is the update service of the rig: a catalogue of three images and the refusals a roost could state.
func updated() update.Config {
	return update.Config{
		Ledger: update.NewLedger(), MaxImage: 1 << 20, Collection: tasks, Type: taskTyp,
		Catalogue: map[[32]byte]update.Image{
			sumOf(imgGood): {Sets: map[string]string{"gpu.firmware": "v2"}},
			sumOf(imgTwo):  {Sets: map[string]string{"gpu.firmware": "v3", "board.firmware": "b7"}},
			sumOf(imgBad):  {Refuse: "bad-image"},
		},
		Refusals: map[string]update.Refusal{
			"bad-image":   badImage,
			"verify-fail": {Task: &update.TaskEnd{Phase: "verify", Messages: []string{"Update.1.0.VerificationFailed"}}},
		},
		Slots: slotsOf,
	}
}

// updateRig is a write rig whose controller takes firmware updates as u says.
func updateRig(t *testing.T, f family, u update.Config, opts ...controller.Option) *wrig {
	t.Helper()
	w := withReset(writesWith(f.forms, nil))
	w.Update = &u
	return writeRig(t, f, append([]controller.Option{controller.WithWrites(w)}, opts...)...)
}

// each runs check on a rig of each family, given u built afresh.
func eachUpdate(t *testing.T, u func() update.Config, check func(f family, w *wrig, l *update.Ledger)) {
	t.Helper()
	for _, f := range families {
		cfg := u()
		check(f, updateRig(t, f, cfg), cfg.Ledger)
	}
}

// push is an upload of body to path, streamed as the view hands it over.
func (w *wrig) push(path string, body []byte, h ...wire.Header) controller.Answer {
	w.t.Helper()
	return w.stream(path, bytes.NewReader(body), int64(len(body)), h...)
}

func (w *wrig) stream(path string, r io.Reader, n int64, h ...wire.Header) controller.Answer {
	w.t.Helper()
	return w.sim.Do(context.Background(), &controller.Request{Method: "POST", Path: path, Stream: r, Length: n,
		Header: append([]wire.Header{basicFor(admin)}, h...)})
}

// part is one part of a multipart body: its head lines, as sent, and its body.
type part struct{ head, body string }

func filePart(body []byte) part {
	return part{`Content-Disposition: form-data; name="UpdateFile"; filename="f.bin"`, string(body)}
}

func paramsPart(json string) part {
	return part{`Content-Disposition: form-data; name="UpdateParameters"`, json}
}

func partNamed(name, body string) part {
	return part{`Content-Disposition: form-data; name="` + name + `"`, body}
}

// form is parts as a multipart body, and the Content-Type that names its boundary.
func mpart(parts ...part) ([]byte, wire.Header) {
	var b bytes.Buffer
	for _, p := range parts {
		b.WriteString("--tytob\r\n" + p.head + "\r\n\r\n" + p.body + "\r\n")
	}
	b.WriteString("--tytob--\r\n")
	return b.Bytes(), wire.Header{Name: "Content-Type", Value: "multipart/form-data; boundary=tytob"}
}

// runs is the ledger's finished and running runs.
func runs(t *testing.T, l *update.Ledger) []update.Run {
	t.Helper()
	return l.Report().Runs
}

// wantRun fails unless the ledger holds exactly one run, with the given fields; the rest are ignored.
func wantRun(t *testing.T, what string, l *update.Ledger, want update.Run) {
	t.Helper()
	got := runs(t, l)
	if len(got) != 1 {
		t.Fatalf("%s: the ledger holds %+v, want one run", what, got)
	}
	r := got[0]
	if r.Controller != "bmc" || r.Target != want.Target || r.State != want.State || r.Phase != want.Phase ||
		r.SHA256 != want.SHA256 || r.Unmapped != want.Unmapped || r.Task != want.Task ||
		!slices.Equal(slices.Sorted(mapKeys(r.Sets)), slices.Sorted(mapKeys(want.Sets))) || r.Started.IsZero() ||
		want.State != "running" && r.Ended == nil {
		t.Errorf("%s: the run is %+v, want %+v", what, r, want)
	}
}

func mapKeys(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// taskOf is the Task a 202 answers: its state, status and message ids.
func taskOf(t *testing.T, a controller.Answer) (loc, state, status string, msgs []string) {
	t.Helper()
	if a.Status != 202 {
		t.Fatalf("the upload answered %d %q, want 202", a.Status, a.Body)
	}
	for _, h := range a.Header {
		if strings.EqualFold(h.Name, "Location") {
			loc = h.Value
		}
	}
	state, _ = valueAt(t, a, "/TaskState")
	status, _ = valueAt(t, a, "/TaskStatus")
	var body struct{ Messages []struct{ MessageId string } }
	if err := json.Unmarshal(a.Body, &body); err != nil {
		t.Fatalf("the Task %q: %v", a.Body, err)
	}
	for _, m := range body.Messages {
		msgs = append(msgs, m.MessageId)
	}
	return loc, strings.Trim(state, `"`), strings.Trim(status, `"`), msgs
}

func TestFirmwarePush(t *testing.T) {
	t.Run("T-MODEL-340", func(t *testing.T) {
		eachUpdate(t, updated, func(f family, w *wrig, l *update.Ledger) {
			a := w.push(pushURI, imgGood)
			loc, state, status, _ := taskOf(t, a)
			if loc != tasks+"/1" || state != "Completed" || status != "OK" {
				t.Errorf("%s: the Task is %q %s %s, want %s/1 Completed OK", f.name, loc, state, status, tasks)
			}
			if typ, _ := valueAt(t, a, "/@odata.type"); typ != `"`+taskTyp+`"` {
				t.Errorf("%s: the Task is of type %s, want %s", f.name, typ, taskTyp)
			}
			w.wantCommands("a push the catalogue names", machine.WriteSlot{Component: "gpu1", Firmware: "firmware",
				Slot: statekey.Pending, Version: "v2"})
			wantRun(t, f.name, l, update.Run{Target: "push", State: "completed", Phase: "done", SHA256: hexOf(imgGood),
				Task: loc, Sets: map[string]string{"gpu1.firmware": "v2"}})
			if got, _ := valueAt(t, w.read(loc), "/TaskState"); got != `"Completed"` {
				t.Errorf("%s: the Task reads %s at its Location, want Completed", f.name, got)
			}
			if c := l.Counts(); c != (update.Counts{}) {
				t.Errorf("%s: status counts %+v after a completed update, want none", f.name, c)
			}
		})
		t.Run("an image that sets two kinds writes each pending slot, in order and in one command", func(t *testing.T) {
			w := updateRig(t, families[0], updated())
			taskOf(t, w.push(pushURI, imgTwo))
			w.wantCommands("a push setting two kinds", machine.Together{Acts: []machine.Act{
				machine.WriteSlot{Component: "board1", Firmware: "firmware", Slot: statekey.Pending, Version: "b7"},
				machine.WriteSlot{Component: "gpu1", Firmware: "firmware", Slot: statekey.Pending, Version: "v3"}}})
		})
		t.Run("the run records the slots written, not every key the image names", func(t *testing.T) {
			cfg := updated()
			w := updateRig(t, families[0], cfg)
			if _, err := cfg.Ledger.Expect(update.Expectation{SHA256: hexOf(imgGood),
				Sets: map[string]string{"gpu.firmware": "v9", "nic.firmware": "n1"}}); err != nil {
				t.Fatal(err)
			}
			loc, _, _, _ := taskOf(t, w.push(pushURI, imgGood))
			wantRun(t, "an image naming a part no slot takes", cfg.Ledger, update.Run{Target: "push", State: "completed",
				Phase: "done", SHA256: hexOf(imgGood), Task: loc, Sets: map[string]string{"gpu1.firmware": "v9"}})
			if got := runs(t, cfg.Ledger)[0].Sets["gpu1.firmware"]; got != "v9" {
				t.Errorf("the run records version %q, want v9", got)
			}
		})
		t.Run("a machine that refuses the write refuses the update", func(t *testing.T) {
			cfg := updated()
			w := updateRig(t, families[0], cfg)
			w.outcome = machine.Refused
			w.wantRefusal("a push the machine refuses", w.push(pushURI, imgGood), families[0].forms.Machine)
			wantRun(t, "a refused write", cfg.Ledger, update.Run{Target: "push", State: "refused", Phase: "apply",
				SHA256: hexOf(imgGood)})
		})
	})

	t.Run("T-MODEL-341", func(t *testing.T) {
		eachUpdate(t, updated, func(f family, w *wrig, l *update.Ledger) {
			a := w.push(pushURI, imgOther)
			w.wantRefusal("an image no digest names", a, f.forms.Unsupported)
			wantArgs(t, f.name+": an image no digest names", a, "upload")
			w.wantNoCommand("an image no digest names")
			wantRun(t, f.name, l, update.Run{Target: "push", State: "refused", Phase: "verify", SHA256: hexOf(imgOther)})
			if c := l.Counts(); c.Refused != 1 || c.Unmapped != 0 {
				t.Errorf("%s: status counts %+v, want one refused", f.name, c)
			}
			if a := w.do("GET", tasks, "", basicFor(admin)); !strings.Contains(string(a.Body), `"Members":[]`) {
				t.Errorf("%s: the Task collection reads %q after a refusal with no Task, want no members", f.name, a.Body)
			}
		})
		t.Run("the roost names how a mismatch is refused", func(t *testing.T) {
			for name, tc := range map[string]struct {
				refusal string
				task    bool
			}{"an immediate answer": {"bad-image", false}, "a Task that ends in an exception": {"verify-fail", true}} {
				t.Run(name, func(t *testing.T) {
					cfg := updated()
					cfg.Mismatch = tc.refusal
					w := updateRig(t, families[0], cfg)
					a := w.push(pushURI, imgOther)
					if tc.task {
						loc, state, status, msgs := taskOf(t, a)
						if loc != tasks+"/1" || state != "Exception" || status != "Critical" ||
							!slices.Equal(msgs, []string{"Update.1.0.VerificationFailed"}) {
							t.Errorf("the Task is %q %s %s %v, want an exception with the message",
								loc, state, status, msgs)
						}
						wantRun(t, name, cfg.Ledger, update.Run{Target: "push", State: "refused", Phase: "verify",
							SHA256: hexOf(imgOther), Task: loc})
					} else {
						w.wantRefusal(name, a, refusalOf(422, profile.Redfish, "OperationNotAllowed"))
						wantRun(t, name, cfg.Ledger, update.Run{Target: "push", State: "refused", Phase: "verify",
							SHA256: hexOf(imgOther)})
					}
					w.wantNoCommand(name)
				})
			}
		})
		t.Run("an image the catalogue refuses is refused by the form it names, whatever the mismatch form", func(t *testing.T) {
			cfg := updated()
			cfg.Mismatch = "verify-fail"
			w := updateRig(t, families[0], cfg)
			w.wantRefusal("a refused image", w.push(pushURI, imgBad), refusalOf(422, profile.Redfish, "OperationNotAllowed"))
			w.wantNoCommand("a refused image")
		})
		t.Run("an image that sets nothing this controller flashes is no image of it", func(t *testing.T) {
			cfg := updated()
			cfg.Slots = func(map[string]string) []machine.WriteSlot { return nil }
			w := updateRig(t, families[0], cfg)
			w.wantRefusal("an image of no slot", w.push(pushURI, imgGood), families[0].forms.Unsupported)
			w.wantNoCommand("an image of no slot")
		})
	})

	t.Run("T-MODEL-342", func(t *testing.T) {
		bare := func() update.Config {
			u := updated()
			u.Catalogue = nil
			return u
		}
		eachUpdate(t, bare, func(f family, w *wrig, l *update.Ledger) {
			loc, state, _, _ := taskOf(t, w.push(pushURI, imgOther))
			if state != "Completed" {
				t.Errorf("%s: an undigested image's Task is %s, want Completed", f.name, state)
			}
			w.wantNoCommand("an image no digest names where none is stated")
			wantRun(t, f.name, l, update.Run{Target: "push", State: "completed", Phase: "done", SHA256: hexOf(imgOther),
				Unmapped: true, Task: loc})
			if c := l.Counts(); c.Unmapped != 1 || c.Refused != 0 {
				t.Errorf("%s: status counts %+v, want one unmapped", f.name, c)
			}
		})
		t.Run("a digest the operator states makes every other image a mismatch", func(t *testing.T) {
			cfg := bare()
			w := updateRig(t, families[0], cfg)
			v9 := update.Expectation{SHA256: hexOf(imgGood), Sets: map[string]string{"gpu.firmware": "v9"}}
			if _, err := cfg.Ledger.Expect(v9); err != nil {
				t.Fatal(err)
			}
			w.wantRefusal("an image beside a stated digest", w.push(pushURI, imgOther), families[0].forms.Unsupported)
		})
	})

	t.Run("an expectation wins over the catalogue, and refuses what it would take", func(t *testing.T) {
		cfg := updated()
		w := updateRig(t, families[0], cfg)
		v9 := update.Expectation{SHA256: hexOf(imgGood), Sets: map[string]string{"gpu.firmware": "v9"}}
		id, err := cfg.Ledger.Expect(v9)
		if err != nil {
			t.Fatal(err)
		}
		taskOf(t, w.push(pushURI, imgGood))
		w.wantCommands("an expected image", machine.WriteSlot{Component: "gpu1", Firmware: "firmware", Slot: statekey.Pending,
			Version: "v9"})
		cfg.Ledger.ClearExpect(id)
		if _, err := cfg.Ledger.Expect(update.Expectation{SHA256: hexOf(imgGood), Refuse: "bad-image"}); err != nil {
			t.Fatal(err)
		}
		w.wantRefusal("an image the operator refuses", w.push(pushURI, imgGood),
			refusalOf(422, profile.Redfish, "OperationNotAllowed"))
		cfg.Ledger.ClearExpects()
		taskOf(t, w.push(pushURI, imgGood))
		if got := w.m.Commands()[len(w.m.Commands())-1].Act; got != (machine.WriteSlot{Component: "gpu1", Firmware: "firmware",
			Slot: statekey.Pending, Version: "v2"}) {
			t.Errorf("after the expectations are cleared the catalogue sets %+v, want v2", got)
		}
	})

	t.Run("an expectation that names a refusal the controller does not state is a mismatch", func(t *testing.T) {
		cfg := updated()
		cfg.Mismatch = "verify-fail"
		w := updateRig(t, families[0], cfg)
		if _, err := cfg.Ledger.Expect(update.Expectation{SHA256: hexOf(imgGood), Refuse: "unstated"}); err != nil {
			t.Fatal(err)
		}
		if _, state, _, msgs := taskOf(t, w.push(pushURI, imgGood)); state != "Exception" ||
			!slices.Equal(msgs, []string{"Update.1.0.VerificationFailed"}) {
			t.Errorf("an unstated refusal ends the Task %s %v, want the mismatch's exception", state, msgs)
		}
		w.wantNoCommand("an unstated refusal")
	})
}

func TestFirmwareRefusedUnread(t *testing.T) {
	eachUpdate(t, updated, func(f family, w *wrig, l *update.Ledger) {
		for what, h := range map[string]struct {
			who  []wire.Header
			want controller.Answer
		}{"without credentials": {nil, f.rules.Unauthorized}, "by a ReadOnly account": {[]wire.Header{basicFor(viewer)},
			f.rules.Forbidden}} {
			r := bytes.NewReader(imgGood)
			got := w.sim.Do(context.Background(), &controller.Request{Method: "POST", Path: pushURI, Stream: r,
				Length: int64(r.Len()), Header: h.who})
			w.wantForm(f.name+": an upload "+what, got, h.want)
			if r.Len() != len(imgGood) {
				t.Errorf("%s: an upload %s was read, %d bytes left of %d", f.name, what, r.Len(), len(imgGood))
			}
		}
		w.sim.Lockdown(true)
		w.wantRefusal("an upload in lockdown", w.push(pushURI, imgGood), f.forms.Lockdown)
		w.sim.Lockdown(false)
		if got := runs(t, l); len(got) != 0 {
			t.Errorf("%s: the ledger holds %+v after uploads that were refused before they began, want none", f.name, got)
		}
		w.wantNoCommand("refused uploads")
	})
}

// An entry of the catalogue with a size is of the image before whatever a site joins to it. What is shown of the image is the
// digest of the whole, as its sender has it.
func TestFirmwareImageOfSize(t *testing.T) {
	long := slices.Concat(imgGood, []byte(", and more of it"))
	joined := func(image []byte) []byte { return slices.Concat(image, []byte("\npassword="+leak)) }
	sets := func(version string, size int) update.Image {
		return update.Image{Sets: map[string]string{"gpu.firmware": version}, Size: int64(size)}
	}
	sized := map[[32]byte]update.Image{sumOf(imgGood): sets("v2", len(imgGood))}
	nested := map[[32]byte]update.Image{sumOf(imgGood): sets("v2", len(imgGood)), sumOf(long): sets("v3", len(long))}
	own := maps.Clone(nested)
	own[sumOf(joined(long))] = sets("v4", 0)
	type row struct {
		name      string
		catalogue map[[32]byte]update.Image
		image     []byte
		expect    []byte // what the operator says sets v9
		want      string // the version set, "" where nothing names the image
	}
	for _, c := range []row{
		{"exactly of the size", sized, imgGood, nil, "v2"},
		{"with text joined to it", sized, joined(imgGood), nil, "v2"},
		{"shorter by a byte", sized, imgGood[:len(imgGood)-1], nil, ""},
		{"as long and another", sized, bytes.ToUpper(imgGood), nil, ""},
		{"whose whole has the digest that is stated of fewer bytes",
			map[[32]byte]update.Image{sumOf(imgGood): sets("v2", len(imgGood)-1), sumOf(imgOther): sets("v3", len(imgGood))},
			imgGood, nil, ""},
		{"with text joined to it, of an entry with no size", map[[32]byte]update.Image{sumOf(imgGood): sets("v2", 0)},
			joined(imgGood), nil, ""},
		{"that holds another at its start", nested, joined(long), nil, "v3"},
		{"that another begins with", nested, joined(imgGood), nil, "v2"},
		{"that has an entry of its own beside those of its start", own, joined(long), nil, "v4"},
		{"that the operator expects whole", sized, joined(imgGood), joined(imgGood), "v9"},
		{"whose start alone the operator expects", sized, joined(imgGood), imgGood, "v2"},
	} {
		t.Run("an image "+c.name, func(t *testing.T) {
			cfg := updated()
			cfg.Catalogue = c.catalogue
			if c.expect != nil {
				_, err := cfg.Ledger.Expect(update.Expectation{SHA256: hexOf(c.expect),
					Sets: map[string]string{"gpu.firmware": "v9"}})
				testkit.Must(t, err)
			}
			w := updateRig(t, families[0], cfg)
			a := w.push(pushURI, c.image)
			want := update.Run{Target: "push", State: "refused", Phase: "verify", SHA256: hexOf(c.image)}
			if c.want == "" {
				w.wantRefusal("the image", a, families[0].forms.Unsupported)
				w.wantNoCommand("the image")
			} else {
				want.Task, _, _, _ = taskOf(t, a)
				want.State, want.Phase, want.Sets = "completed", "done", map[string]string{"gpu1.firmware": c.want}
				w.wantCommands("the image", machine.WriteSlot{Component: "gpu1", Firmware: "firmware", Slot: statekey.Pending,
					Version: c.want})
				wantNoTrace(t, "the image", w, cfg.Ledger, a, leak)
			}
			wantRun(t, "the image", cfg.Ledger, want)
		})
	}
	for name, send := range map[string]func(*testing.T, *wrig, []byte) controller.Answer{
		"in a form": func(_ *testing.T, w *wrig, image []byte) controller.Answer {
			body, ct := mpart(filePart(image))
			return w.push(multiURI, body, ct)
		},
		"fetched": func(t *testing.T, w *wrig, image []byte) controller.Answer {
			return w.simple(simpleBody(serve(t, true, plain(served(image))).uri("fw.bin"), "HTTPS"))
		},
	} {
		t.Run("an image with text joined to it "+name, func(t *testing.T) {
			cfg := fetching(t, new(atomic.Int32))()
			cfg.Catalogue = sized
			w := updateRig(t, families[0], cfg)
			taskOf(t, send(t, w, joined(imgGood)))
			w.wantCommands("the image", machine.WriteSlot{Component: "gpu1", Firmware: "firmware", Slot: statekey.Pending,
				Version: "v2"})
		})
	}
	t.Run("an image that what is joined to it takes over the bound", func(t *testing.T) {
		cfg := updated()
		cfg.Catalogue, cfg.MaxImage = sized, int64(len(imgGood))
		w := updateRig(t, families[0], cfg)
		body, ct := mpart(filePart(joined(imgGood)))
		w.wantRefusal("the image", w.push(multiURI, body, ct), families[0].forms.Malformed)
		w.wantNoCommand("the image")
	})
}

func TestFirmwareMultipart(t *testing.T) {
	apply := `{"Targets":["` + inventory + `/gpu"],"@Redfish.OperationApplyTime":"Immediate"}`
	t.Run("T-MODEL-344", func(t *testing.T) {
		t.Run("only the file part is hashed", func(t *testing.T) {
			eachUpdate(t, updated, func(f family, w *wrig, l *update.Ledger) {
				body, ct := mpart(paramsPart(apply), filePart(imgGood))
				a := w.push(multiURI, body, ct)
				loc, state, _, _ := taskOf(t, a)
				w.wantCommands("a multipart push", machine.WriteSlot{Component: "gpu1", Firmware: "firmware",
					Slot: statekey.Pending, Version: "v2"})
				wantRun(t, f.name, l, update.Run{Target: "multipart", State: "completed", Phase: "done",
					SHA256: hexOf(imgGood), Sets: map[string]string{"gpu1.firmware": "v2"}, Task: loc})
				if state != "Completed" {
					t.Errorf("%s: the Task is %s, want Completed", f.name, state)
				}
			})
		})
		t.Run("the parameters may follow the file, and may be left out", func(t *testing.T) {
			for name, parts := range map[string][]part{"after": {filePart(imgGood), paramsPart(apply)},
				"none": {filePart(imgGood)}} {
				w := updateRig(t, families[0], updated())
				body, ct := mpart(parts...)
				if _, state, _, _ := taskOf(t, w.push(multiURI, body, ct)); state != "Completed" {
					t.Errorf("%s: the Task is %s, want Completed", name, state)
				}
			}
		})
		t.Run("the digest is of the bytes sent, whatever transfer encoding the part claims", func(t *testing.T) {
			cfg := updated()
			cfg.Catalogue = nil
			w := updateRig(t, families[0], cfg)
			raw := []byte("=41=42 not decoded")
			p := filePart(raw)
			p.head += "\r\nContent-Transfer-Encoding: quoted-printable"
			body, ct := mpart(p)
			taskOf(t, w.push(multiURI, body, ct))
			if got := runs(t, cfg.Ledger); len(got) != 1 || got[0].SHA256 != hexOf(raw) {
				t.Errorf("the run holds %+v, want the digest of the encoded bytes", got)
			}
		})
		big := strings.Repeat("a", 4<<10+1)
		oem := func(i int) part { return partNamed("Oem"+strconv.Itoa(i), "x") }
		longHead := filePart(imgGood)
		longHead.head += "\r\nX-Filler: " + strings.Repeat("h", 9<<10)
		for name, tc := range map[string]struct {
			parts []part
			ct    string // the Content-Type, where it is not the form's
		}{
			"parameters over 4 KiB":         {parts: []part{paramsPart(`{"Targets":["` + big + `"]}`), filePart(imgGood)}},
			"a fifth part":                  {parts: []part{paramsPart(apply), filePart(imgGood), oem(1), oem(2), oem(3)}},
			"no file part":                  {parts: []part{paramsPart(apply)}},
			"two file parts":                {parts: []part{filePart(imgGood), filePart(imgGood)}},
			"two parameter parts":           {parts: []part{paramsPart(apply), paramsPart(apply), filePart(imgGood)}},
			"a part of another name":        {parts: []part{partNamed("Other", "x"), filePart(imgGood)}},
			"parameters that are no JSON":   {parts: []part{paramsPart(`{"Targets":[` + leak), filePart(imgGood)}},
			"a parameter of the wrong type": {parts: []part{paramsPart(`{"Targets":[1]}`), filePart(imgGood)}},
			"a repeated parameter":          {parts: []part{paramsPart(`{"Targets":[],"Targets":[]}`), filePart(imgGood)}},
			"targets that are no list":      {parts: []part{paramsPart(`{"Targets":"` + leak + `"}`), filePart(imgGood)}},
			"too many targets": {parts: []part{paramsPart(`{"Targets":[` + strings.Repeat(`"/x",`, 16) + `"/x"]}`),
				filePart(imgGood)}},
			"an apply time that is no word": {parts: []part{paramsPart(`{"@Redfish.OperationApplyTime":"` + leak + `"}`),
				filePart(imgGood)}},
			"a part head over 8 KiB": {parts: []part{longHead}},
			"a part with no name":    {parts: []part{{`Content-Type: application/octet-stream`, "x"}}},
			"a Content-Type that is no form": {parts: []part{filePart(imgGood)},
				ct: "application/octet-stream; boundary=tytob"},
			"a form of another multipart type": {parts: []part{filePart(imgGood)}, ct: "multipart/mixed; boundary=tytob"},
			"a form with no boundary":          {parts: []part{filePart(imgGood)}, ct: "multipart/form-data"},
			"no Content-Type":                  {parts: []part{filePart(imgGood)}, ct: "-"},
		} {
			t.Run(name+" is refused", func(t *testing.T) {
				eachUpdate(t, updated, func(f family, w *wrig, l *update.Ledger) {
					body, ct := mpart(tc.parts...)
					hs := []wire.Header{ct}
					switch tc.ct {
					case "-":
						hs = nil
					case "":
					default:
						hs = []wire.Header{{Name: "Content-Type", Value: tc.ct}}
					}
					a := w.push(multiURI, body, hs...)
					w.wantRefusal(name, a, f.forms.Malformed)
					if bytes.Contains(a.Body, []byte(leak)) {
						t.Errorf("%s: the refusal repeats what the client sent: %q", f.name, a.Body)
					}
					w.wantNoCommand(name)
					wantRun(t, name, l, update.Run{Target: "multipart", State: "refused", Phase: "transfer"})
				})
			})
		}
		t.Run("parameters a client may add are taken: unknown members, and every apply time", func(t *testing.T) {
			w := updateRig(t, families[0], updated())
			for _, p := range []string{`{"Targets":[],"ForceUpdate":true}`, `{"Targets":[],"Oem":{"Vendor":{"x":1}}}`,
				`{"` + leak + `":1}`, `{"@Redfish.OperationApplyTime":"Immediate"}`, `{"@Redfish.OperationApplyTime":"OnReset"}`,
				`{"@Redfish.OperationApplyTime":"AtMaintenanceWindowStart"}`,
				`{"@Redfish.OperationApplyTime":"InMaintenanceWindowOnReset"}`,
				`{"@Redfish.OperationApplyTime":"OnStartUpdateRequest"}`, `{"@Redfish.OperationApplyTime":"OnTargetReset"}`} {
				body, ct := mpart(paramsPart(p), filePart(imgGood))
				if a := w.push(multiURI, body, ct); a.Status != 202 {
					t.Errorf("parameters %s answered %d, want taken", p, a.Status)
				}
			}
		})
		t.Run("parameters are held to 4 KiB, however well formed", func(t *testing.T) {
			w := updateRig(t, families[0], updated())
			for size, taken := range map[int]bool{4096: true, 4097: false} {
				p := `{"Targets":[]` + strings.Repeat(" ", size-len(`{"Targets":[]}`)) + `}`
				body, ct := mpart(paramsPart(p), filePart(imgGood))
				if a := w.push(multiURI, body, ct); (a.Status == 202) != taken {
					t.Errorf("parameters of %d bytes answered %d, want taken %v", size, a.Status, taken)
				}
			}
		})
		t.Run("a boundary is held to 70 characters", func(t *testing.T) {
			w := updateRig(t, families[0], updated())
			for n, taken := range map[int]bool{70: true, 71: false} {
				b := strings.Repeat("b", n)
				body, _ := mpart(filePart(imgGood))
				body = bytes.ReplaceAll(body, []byte("tytob"), []byte(b))
				ct := wire.Header{Name: "Content-Type", Value: "multipart/form-data; boundary=" + b}
				if a := w.push(multiURI, body, ct); (a.Status == 202) != taken {
					t.Errorf("a boundary of %d characters answered %d, want taken %v", n, a.Status, taken)
				}
			}
		})
		t.Run("a form whose transfer breaks inside the file is abandoned", func(t *testing.T) {
			cfg := updated()
			w := updateRig(t, families[0], cfg)
			body, ct := mpart(filePart(imgGood))
			broken := io.MultiReader(bytes.NewReader(body[:len(body)-20]), errReader{})
			if a := w.stream(multiURI, broken, int64(len(body)), ct); !a.Unanswered {
				t.Errorf("a broken form answered %d, want none", a.Status)
			}
			wantRun(t, "a broken form", cfg.Ledger, update.Run{Target: "multipart", State: "abandoned", Phase: "transfer"})
		})
		t.Run("an extension part is held to 4 KiB", func(t *testing.T) {
			w := updateRig(t, families[0], updated())
			for size, taken := range map[int]bool{4096: true, 4097: false} {
				body, ct := mpart(partNamed("OemX", strings.Repeat("a", size)), filePart(imgGood))
				a := w.push(multiURI, body, ct)
				if taken {
					taskOf(t, a)
				} else {
					w.wantRefusal("an extension part of "+strconv.Itoa(size), a, families[0].forms.Malformed)
				}
			}
		})
		t.Run("a form that opens with more than a head may hold is not read on", func(t *testing.T) {
			cfg := updated()
			w := updateRig(t, families[0], cfg)
			body, ct := mpart(filePart(imgGood))
			in := &metered{r: io.MultiReader(strings.NewReader(strings.Repeat("x\r\n", 1<<18)), bytes.NewReader(body))}
			if a := w.stream(multiURI, in, int64(3<<18+len(body)), ct); a.Status/100 == 2 {
				t.Errorf("a form of a megabyte of preamble answered %d, want it refused", a.Status)
			}
			if in.n > 64<<10 {
				t.Errorf("a form of a megabyte of preamble was read to %d bytes, want the head's room only", in.n)
			}
			w.wantNoCommand("a form of a megabyte of preamble")
		})
		t.Run("a body that ends before its closing boundary is refused", func(t *testing.T) {
			w := updateRig(t, families[0], updated())
			body, ct := mpart(filePart(imgGood))
			cut := body[:len(body)-len("--tytob--\r\n")]
			w.wantRefusal("a form with no end", w.push(multiURI, cut, ct), families[0].forms.Malformed)
			w.wantNoCommand("a form with no end")
		})
	})
	t.Run("a file part over the image bound is too large, though the form fits the stream's", func(t *testing.T) {
		cfg := updated()
		cfg.MaxImage = 64
		w := updateRig(t, families[0], cfg)
		body, ct := mpart(filePart(bytes.Repeat([]byte("z"), 65)))
		w.wantRefusal("a file part over the bound", w.push(multiURI, body, ct), families[0].forms.Malformed)
		wantRun(t, "a file part over the bound", cfg.Ledger, update.Run{Target: "multipart", State: "refused",
			Phase: "transfer"})
		w.wantNoCommand("a file part over the bound")
	})
}

func TestFirmwareBounds(t *testing.T) {
	t.Run("the bounds on an image", func(t *testing.T) {
		for name, named := range map[string]string{"by default": "", "by the form the roost names": "bad-image"} {
			t.Run("an image declared over the bound is refused unread "+name, func(t *testing.T) {
				cfg := updated()
				cfg.TooLarge = named
				w := updateRig(t, families[0], cfg)
				a := w.sim.Do(context.Background(), &controller.Request{Method: "POST", Path: pushURI, Unread: true,
					Header: []wire.Header{basicFor(admin)}})
				want := families[0].forms.Malformed
				if named != "" {
					want = refusalOf(422, profile.Redfish, "OperationNotAllowed")
				}
				w.wantRefusal("an image over the bound", a, want)
				wantRun(t, "an image over the bound", cfg.Ledger, update.Run{Target: "push", State: "refused",
					Phase: "transfer"})
				w.wantNoCommand("an image over the bound")
				if len(w.sim.Unmodelled()) != 0 {
					t.Errorf("a refused image is listed as unmodelled: %+v", w.sim.Unmodelled())
				}
			})
		}
		t.Run("a stream declared over the bound is not read either", func(t *testing.T) {
			cfg := updated()
			cfg.MaxImage = 8
			w := updateRig(t, families[0], cfg)
			r := bytes.NewReader(imgGood)
			w.wantRefusal("a stream over the bound", w.stream(pushURI, r, int64(r.Len())), families[0].forms.Malformed)
			if r.Len() != len(imgGood) {
				t.Errorf("a stream over the bound was read, %d bytes left of %d", r.Len(), len(imgGood))
			}
		})
		t.Run("an image of no bytes is malformed, and sets nothing", func(t *testing.T) {
			eachUpdate(t, func() update.Config { u := updated(); u.Catalogue = nil; return u },
				func(f family, w *wrig, l *update.Ledger) {
					w.wantRefusal("an empty image", w.push(pushURI, nil), f.forms.Malformed)
					wantRun(t, f.name, l, update.Run{Target: "push", State: "refused", Phase: "transfer"})
					w.wantNoCommand("an empty image")
				})
		})
		t.Run("an image of exactly the bound is taken", func(t *testing.T) {
			cfg := updated()
			cfg.MaxImage = int64(len(imgGood))
			w := updateRig(t, families[0], cfg)
			taskOf(t, w.push(pushURI, imgGood))
		})
	})

	t.Run("T-MODEL-349", func(t *testing.T) {
		for name, named := range map[string]string{"by default": "", "by the form the roost names": "bad-image"} {
			t.Run("a second update while one runs is refused busy, unread, "+name, func(t *testing.T) {
				cfg := updated()
				cfg.Busy = named
				w := updateRig(t, families[0], cfg)
				pr, pw := io.Pipe()
				first := make(chan controller.Answer, 1)
				go func() { first <- w.stream(pushURI, io.LimitReader(pr, int64(len(imgGood))), int64(len(imgGood))) }()
				if _, err := pw.Write(imgGood[:4]); err != nil { // the write returns once the first update has read it
					t.Fatal(err)
				}
				if c := cfg.Ledger.Counts(); c.Running != 1 {
					t.Fatalf("status counts %+v while an image streams, want one running", c)
				}
				second := bytes.NewReader(imgGood)
				a := w.stream(pushURI, second, int64(second.Len()))
				want := families[0].forms.Unsupported
				if named != "" {
					want = refusalOf(422, profile.Redfish, "OperationNotAllowed")
				}
				w.wantRefusal("a second update", a, want)
				if named == "" {
					wantArgs(t, "a second update", a, "upload")
				}
				if second.Len() != len(imgGood) {
					t.Errorf("a refused second update was read, %d bytes left of %d", second.Len(), len(imgGood))
				}
				if _, err := pw.Write(imgGood[4:]); err != nil {
					t.Fatal(err)
				}
				taskOf(t, <-first)
				if got := runs(t, cfg.Ledger); len(got) != 2 || got[0].State != "completed" || got[1].State != "refused" ||
					got[1].SHA256 != "" {
					t.Errorf("the ledger holds %+v, want the first completed and the second refused with no digest", got)
				}
				if c := cfg.Ledger.Counts(); c != (update.Counts{Refused: 1}) {
					t.Errorf("status counts %+v, want one refused and none running", c)
				}
				taskOf(t, w.push(pushURI, imgGood)) // the first has ended: nothing holds the controller
			})
		}
		t.Run("an update a reset overtook holds no claim on the controller's next life", func(t *testing.T) {
			cfg := updated()
			w := updateRig(t, families[0], cfg)
			stale := streaming(t, w, imgGood)
			w.sim.Reset()
			w.after(bootPause)
			fresh := streaming(t, w, imgGood)
			stale.finish(t)
			if a := <-stale.answer; !a.Unanswered {
				t.Errorf("the overtaken update answered %+v, want none", a)
			}
			w.wantRefusal("a push while the new life's update runs", w.push(pushURI, imgGood), families[0].forms.Unsupported)
			fresh.finish(t)
			taskOf(t, <-fresh.answer)
		})
		t.Run("an image's size is judged before the claim", func(t *testing.T) {
			cfg := updated()
			cfg.TooLarge = "bad-image"
			w := updateRig(t, families[0], cfg)
			running := streaming(t, w, imgGood)
			a := w.sim.Do(context.Background(), &controller.Request{Method: "POST", Path: pushURI, Unread: true,
				Header: []wire.Header{basicFor(admin)}})
			w.wantRefusal("an image over the bound while one runs", a, refusalOf(422, profile.Redfish, "OperationNotAllowed"))
			w.wantRefusal("an empty image while one runs", w.push(pushURI, nil), families[0].forms.Malformed)
			running.finish(t)
			taskOf(t, <-running.answer)
		})
		t.Run("a transfer that breaks is abandoned, drops the connection and frees the controller", func(t *testing.T) {
			cfg := updated()
			w := updateRig(t, families[0], cfg)
			broken := io.MultiReader(bytes.NewReader(imgGood[:5]), errReader{})
			if a := w.stream(pushURI, broken, int64(len(imgGood))); !a.Unanswered {
				t.Errorf("a broken transfer answered %+v, want none", a)
			}
			wantRun(t, "a broken transfer", cfg.Ledger, update.Run{Target: "push", State: "abandoned", Phase: "transfer"})
			w.wantNoCommand("a broken transfer")
			taskOf(t, w.push(pushURI, imgGood))
		})
		t.Run("an update the controller's reset overtakes is abandoned, and sets nothing", func(t *testing.T) {
			cfg := updated()
			w := updateRig(t, families[0], cfg)
			pr, pw := io.Pipe()
			first := make(chan controller.Answer, 1)
			go func() { first <- w.stream(pushURI, io.LimitReader(pr, int64(len(imgGood))), int64(len(imgGood))) }()
			if _, err := pw.Write(imgGood[:4]); err != nil {
				t.Fatal(err)
			}
			w.sim.Reset()
			w.after(bootPause)
			if _, err := pw.Write(imgGood[4:]); err != nil {
				t.Fatal(err)
			}
			if a := <-first; !a.Unanswered {
				t.Errorf("an update overtaken by a reset answered %+v, want none", a)
			}
			wantRun(t, "an update overtaken by a reset", cfg.Ledger, update.Run{Target: "push", State: "abandoned",
				Phase: "transfer", SHA256: hexOf(imgGood)})
			for _, c := range w.m.Commands() {
				if _, wrote := c.Act.(machine.WriteSlot); wrote {
					t.Errorf("an update overtaken by a reset wrote %+v, want no slot written", c)
				}
			}
			if n, _ := valueAt(t, w.read(tasks), "/Members@odata.count"); n != "0" {
				t.Errorf("the collection counts %s, want no Task made", n)
			}
		})
		t.Run("without the capability an upload is unsupported as it was, and no body is streamed", func(t *testing.T) {
			w := writeRig(t, families[0])
			if _, ok := w.sim.Streams("POST", pushURI); ok {
				t.Error("a controller with no update service streams the push body")
			}
			w.wantRefusal("a push", w.push(pushURI, imgGood), families[0].forms.Unsupported)
			w.wantUnmodelled("a push", controller.UnmodelledWrite{Method: "POST", Path: pushURI, Count: 1})
		})
	})
}

// metered is a reader that counts the bytes read from it.
type metered struct {
	r io.Reader
	n int
}

func (m *metered) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	m.n += n
	return n, err
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("the client went away") }

func TestFirmwareStreams(t *testing.T) {
	cfg := updated()
	w := updateRig(t, families[0], cfg)
	for _, tc := range []struct {
		what, method, path string
		limit              int64
		ok                 bool
	}{
		{"a push", "POST", pushURI, cfg.MaxImage, true},
		{"a push by another method", "PUT", pushURI, 0, false},
		{"a multipart push", "POST", multiURI, cfg.MaxImage + 64<<10, true},
		{"a SimpleUpdate", "POST", simpleURI, 0, false},
		{"another path", "POST", reset1, 0, false},
	} {
		if limit, ok := w.sim.Streams(tc.method, tc.path); ok != tc.ok || limit != tc.limit {
			t.Errorf("%s streams as %d, %v, want %d, %v", tc.what, limit, ok, tc.limit, tc.ok)
		}
	}
	t.Run("a path a relay owns is not streamed", func(t *testing.T) {
		spy := relaySpy{Controller: controllertest.New(func(context.Context, controllertest.Seen) controller.Answer {
			return controller.Answer{Status: 200}
		})}
		relayed := updateRig(t, families[0], updated(), relaying(func(p string) bool { return p == pushURI }, spy))
		if _, ok := relayed.sim.Streams("POST", pushURI); ok {
			t.Error("a push a relay owns is streamed")
		}
		if _, ok := relayed.sim.Streams("POST", multiURI); !ok {
			t.Error("a push the controller owns is not streamed beside one a relay owns")
		}
	})
	t.Run("a simple update stays unsupported and is listed", func(t *testing.T) {
		w := updateRig(t, families[0], updated())
		w.wantRefusal("a SimpleUpdate", w.write("POST", simpleURI, `{"ImageURI":"http://192.0.2.9/fw.bin"}`),
			families[0].forms.Unsupported)
		w.wantUnmodelled("a SimpleUpdate", controller.UnmodelledWrite{Method: "POST", Path: simpleURI, Count: 1})
	})
}

func TestUpdateTasks(t *testing.T) {
	t.Run("T-MODEL-351", func(t *testing.T) {
		t.Run("a Task and the collection read, and an unknown Task is not found", func(t *testing.T) {
			w := updateRig(t, families[0], updated())
			loc, _, _, _ := taskOf(t, w.push(pushURI, imgGood))
			for _, p := range []string{tasks, loc} {
				bare, slashed := w.read(p), w.read(p+"/")
				if slashed.Status != 200 || !bytes.Equal(slashed.Body, bare.Body) {
					t.Errorf("GET %s/ = %d %s, want what it is without its slash", p, slashed.Status, slashed.Body)
				}
			}
			coll := w.read(tasks)
			if n, _ := valueAt(t, coll, "/Members@odata.count"); n != "1" {
				t.Errorf("the collection counts %s members, want 1", n)
			}
			var listed struct{ Members []map[string]string }
			if err := json.Unmarshal(coll.Body, &listed); err != nil || len(listed.Members) != 1 ||
				listed.Members[0]["@odata.id"] != loc {
				t.Errorf("the collection lists %+v, %v, want %s", listed.Members, err, loc)
			}
			member := w.read(loc)
			for ptr, want := range map[string]string{"/@odata.id": `"` + loc + `"`, "/Id": `"1"`, "/PercentComplete": "100",
				"/TaskState": `"Completed"`} {
				if got, _ := valueAt(t, member, ptr); got != want {
					t.Errorf("the Task reads %s at %s, want %s", got, ptr, want)
				}
			}
			for _, p := range []string{start(t, member), end(t, member)} {
				if _, err := time.Parse(time.RFC3339, p); err != nil {
					t.Errorf("a Task time %q is no RFC 3339 time", p)
				}
			}
			if a := w.do("GET", tasks+"/99", "", basicFor(admin)); a.Status != 404 {
				t.Errorf("an unknown Task = %d, want 404", a.Status)
			}
			if a := w.do("GET", tasks+"/99/", "", basicFor(admin)); a.Status != 404 {
				t.Errorf("an unknown Task with a slash = %d, want 404", a.Status)
			}
			if a := w.do("GET", tasks+"/1/extra", "", basicFor(admin)); a.Status != 404 {
				t.Errorf("a path below a Task = %d, want 404", a.Status)
			}
			if a := w.do("GET", tasks, "", wire.Header{}); a.Status != 401 {
				t.Errorf("the collection without credentials = %d, want 401", a.Status)
			}
		})
		t.Run("a path that only begins with the collection's is not a Task's", func(t *testing.T) {
			cfg := updated()
			cfg.Collection = updateService[:len(updateService)-len("Service")]
			w := updateRig(t, families[0], cfg)
			if a := w.read(updateService); a.Status != 200 {
				t.Errorf("the update service beside a collection at %s = %d, want it read as captured", cfg.Collection, a.Status)
			}
		})
		t.Run("Task ids belong to the node's ledger, not to one controller's life", func(t *testing.T) {
			cfg := updated()
			taskOf(t, updateRig(t, families[0], cfg).push(pushURI, imgGood))
			again := updateRig(t, families[0], cfg) // the controller anew, at another level, with the node's ledger
			if loc, _, _, _ := taskOf(t, again.push(pushURI, imgGood)); loc != tasks+"/2" {
				t.Errorf("the next controller's first Task is %s, want %s/2", loc, tasks)
			}
		})
		t.Run("the oldest finished Task is evicted at 16", func(t *testing.T) {
			w := updateRig(t, families[0], updated())
			for range 17 {
				taskOf(t, w.push(pushURI, imgGood))
			}
			if n, _ := valueAt(t, w.read(tasks), "/Members@odata.count"); n != "16" {
				t.Errorf("the collection counts %s after 17 updates, want 16", n)
			}
			if a := w.do("GET", tasks+"/1", "", basicFor(admin)); a.Status != 404 {
				t.Errorf("the oldest Task = %d, want evicted", a.Status)
			}
			if a := w.do("GET", tasks+"/2", "", basicFor(admin)); a.Status != 200 {
				t.Errorf("the second Task = %d, want held", a.Status)
			}
		})
		t.Run("a controller reset ends every Task and leaves their ids unused", func(t *testing.T) {
			w := updateRig(t, families[0], updated())
			loc, _, _, _ := taskOf(t, w.push(pushURI, imgGood))
			w.sim.Reset()
			w.after(bootPause)
			if a := w.do("GET", loc, "", basicFor(admin)); a.Status != 404 {
				t.Errorf("a Task after the controller's reset = %d, want gone", a.Status)
			}
			if n, _ := valueAt(t, w.read(tasks), "/Members@odata.count"); n != "0" {
				t.Errorf("the collection counts %s after the reset, want none", n)
			}
			if again, _, _, _ := taskOf(t, w.push(pushURI, imgGood)); again != tasks+"/2" {
				t.Errorf("the first Task after the reset is %s, want %s/2: an old Location must stay gone", again, tasks)
			}
		})
	})
}

func start(t *testing.T, a controller.Answer) string {
	t.Helper()
	s, _ := valueAt(t, a, "/StartTime")
	return strings.Trim(s, `"`)
}
func end(t *testing.T, a controller.Answer) string {
	t.Helper()
	s, _ := valueAt(t, a, "/EndTime")
	return strings.Trim(s, `"`)
}

func TestUpdateWrites(t *testing.T) {
	t.Run("a refusal the controller cannot answer is refused when it is built", func(t *testing.T) {
		for name, mutate := range map[string]func(*update.Config){
			"nothing amiss": func(*update.Config) {},
			"an unknown message": func(u *update.Config) {
				u.Refusals["bad-image"] = update.Refusal{Now: &profile.Refusal{Status: 400, Form: profile.Redfish,
					Message: "NoSuchMessage"}}
			},
			"a refusal that is neither": func(u *update.Config) { u.Refusals["bad-image"] = update.Refusal{} },
			"a refusal that is both": func(u *update.Config) {
				r := u.Refusals["verify-fail"]
				r.Now = badImage.Now
				u.Refusals["verify-fail"] = r
			},
			"a form named that is not stated": func(u *update.Config) { u.Busy = "nowhere" },
			"steps that name no refusal": func(u *update.Config) {
				u.Follows = func(machine.Instant, []machine.WriteSlot) bool { return true }
			},
			"steps that name a refusal not stated": func(u *update.Config) {
				u.Follows, u.Blocked = func(machine.Instant, []machine.WriteSlot) bool { return true }, "nowhere"
			},
			"a requirement that names a refusal not stated": func(u *update.Config) {
				u.Requires = []update.Requirement{{Refusal: "nowhere"}}
			},
			"no bound on an image": func(u *update.Config) { u.MaxImage = 0 },
			"no ledger":            func(u *update.Config) { u.Ledger = nil },
			"an install with no rules": func(u *update.Config) {
				u.Installs = update.Installs{Computer: "host", Part: "board1"}
			},
			"a verification that ends before it starts": func(u *update.Config) {
				u.Phases = &update.Phases{Verify: update.PhaseTime{For: -time.Second}}
				u.Rule = func(string, string) update.FlashRule { return update.FlashRule{} }
			},
			"an application longer than any": func(u *update.Config) {
				u.Phases = &update.Phases{Apply: update.PhaseTime{For: math.MaxInt64}}
				u.Rule = func(string, string) update.FlashRule { return update.FlashRule{} }
			},
			"a lock whose busy form is a task": func(u *update.Config) {
				u.Phases = &update.Phases{Verify: update.PhaseTime{For: time.Second}, LockWrites: true}
				u.Rule = func(string, string) update.FlashRule { return update.FlashRule{} }
				u.Busy = "verify-fail"
			},
		} {
			u := updated()
			mutate(&u)
			w := withReset(writesWith(formsA, nil))
			w.Update = &u
			clk := clock.NewDriven(epoch)
			m := machinetest.New(clk, nil)
			_, err := controller.New(writeTree(), direct, m, clk, controller.WithWrites(w),
				controller.WithBootTime("bmc", bootPause))
			if built := err == nil; built != (name == "nothing amiss") {
				t.Errorf("%s: building a controller = %v", name, err)
			}
		}
	})
}

// upload is an image streaming to the controller, its first bytes read.
type upload struct {
	w      *io.PipeWriter
	rest   []byte
	answer chan controller.Answer
}

// streaming starts a push of image and returns once the controller has read its first bytes.
func streaming(t *testing.T, w *wrig, image []byte) *upload {
	t.Helper()
	pr, pw := io.Pipe()
	u := &upload{w: pw, rest: image[4:], answer: make(chan controller.Answer, 1)}
	go func() { u.answer <- w.stream(pushURI, io.LimitReader(pr, int64(len(image))), int64(len(image))) }()
	wrote := make(chan error, 1)
	go func() { _, err := pw.Write(image[:4]); wrote <- err }() // returns once the controller has read it
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatal(err)
		}
	case a := <-u.answer:
		t.Fatalf("an upload was answered %d %s before it was read", a.Status, a.Body)
	}
	return u
}

// finish sends the rest of the image.
func (u *upload) finish(t *testing.T) {
	t.Helper()
	if _, err := u.w.Write(u.rest); err != nil {
		t.Fatal(err)
	}
}

// wantArgs fails unless a's one message carries args.
func wantArgs(t *testing.T, what string, a controller.Answer, args ...string) {
	t.Helper()
	var body struct {
		Error struct {
			Info []struct{ MessageArgs []string } `json:"@Message.ExtendedInfo"`
		} `json:"error"`
	}
	if err := json.Unmarshal(a.Body, &body); err != nil || len(body.Error.Info) != 1 ||
		!slices.Equal(body.Error.Info[0].MessageArgs, args) {
		t.Errorf("%s: the answer %s, want one message of the arguments %q", what, a.Body, args)
	}
}

// The 404 of an unknown Task is dated as any other answer is, at the time it is made.
func TestUnknownTaskIsDated(t *testing.T) {
	eachUpdate(t, updated, func(_ family, w *wrig, _ *update.Ledger) {
		w.after(time.Hour)
		a := w.do("GET", tasks+"/99", "", basicFor(admin))
		var dates []string
		for _, h := range a.Header {
			if h.Name == "Date" {
				dates = append(dates, h.Value)
			}
		}
		if want := w.clk.Now().UTC().Format(http.TimeFormat); a.Status != 404 || !slices.Equal(dates, []string{want}) {
			t.Errorf("an unknown Task = %d dated %q, want 404 dated %q", a.Status, dates, want)
		}
	})
}
