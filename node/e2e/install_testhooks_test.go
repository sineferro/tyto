// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
)

const (
	cardSet     = "platforms/card/controllers/bmc/L1.yaml"
	imageOS     = "tyto-synthetic-os-image" // of the catalogue's size; sets the disk's os and loader, and the card's nic
	cardSystem  = "/redfish/v1/Systems/1"
	installTime = 5 * time.Minute
)

// heldImage is a server that holds image back until it is let go.
type heldImage struct {
	host          string
	entered, gone chan struct{}
	free          func()
}

func holdImage(t *testing.T, image string) heldImage {
	t.Helper()
	free := make(chan struct{})
	h := heldImage{entered: make(chan struct{}, 8), gone: make(chan struct{}, 8), free: sync.OnceFunc(func() { close(free) })}
	srv := imageServer(t, func(w http.ResponseWriter, req *http.Request) {
		h.entered <- struct{}{}
		select {
		case <-free:
			_, _ = io.WriteString(w, image)
		case <-req.Context().Done():
			h.gone <- struct{}{}
		}
	})
	t.Cleanup(h.free)
	h.host = strings.TrimPrefix(srv.URL, "https://")
	return h
}

// cardLinked serves the card, changed so, with the link on that its update needs.
func cardLinked(t *testing.T, changes ...machines.Change) *replay {
	t.Helper()
	watchMoves(t)
	r := firstModelled(t, machines.CraftedNamed(t, "card", changes...))
	r.link(t)
	return r
}

func (r *replay) link(t *testing.T) {
	t.Helper()
	if got := r.Fetch(t, "PATCH", cardSystem+"/Settings", `{"Oem":{"Synthetic":{"Link":true}}}`); got.Status/100 != 2 {
		t.Fatalf("the link set on = %d %s", got.Status, got.Body)
	}
}

// installs sends a SimpleUpdate of the image at h, by an address with no scheme.
func (r *replay) installs(t *testing.T, h heldImage) *wire.Response {
	t.Helper()
	return r.Fetch(t, "POST", simpleOf(t, r),
		fmt.Sprintf(`{"ImageURI":"%s//os/image","TransferProtocol":"HTTPS"}`, h.host))
}

// started is installs, taken, and the Task that it is answered with, once its image is asked for.
func (r *replay) started(t *testing.T, h heldImage) string {
	t.Helper()
	got := r.installs(t, h)
	loc, _ := wire.Get(got.Headers, "Location")
	if got.Status != 202 || loc == "" {
		t.Fatalf("a SimpleUpdate = %d %s at %q, want 202 and a Task", got.Status, got.Body, loc)
	}
	nodetest.Within(t, h.entered)
	return loc
}

// wantCard fails unless the card's computer shows progress, and its inventory these versions.
func (r *replay) wantCard(t *testing.T, when, progress, system, loader, nic string) {
	t.Helper()
	const inventory = "/redfish/v1/UpdateService/FirmwareInventory/"
	for at, want := range map[[2]string]string{{cardSystem, "/BootProgress/LastState"}: progress,
		{inventory + "OS", "/Version"}: system, {inventory + "Loader", "/Version"}: loader,
		{inventory + "Card", "/Version"}: nic} {
		if got := servedLiteral(t, r, at[0], at[1]); got != `"`+want+`"` {
			t.Errorf("%s %s#%s is %s, want %s", when, at[0], at[1], got, want)
		}
	}
}

const booted = "SystemHardwareInitializationComplete"

// A client installs a card's system: its update is answered before the image is fetched and its Task is done once the image has
// arrived, while the computer installs it, boots the new system, and has the card's own firmware wait for a cycle. What the
// client joined to the image changes nothing of that, and nothing of it is shown.
func TestCardInstalledByUpdate(t *testing.T) {
	const secret = "SECRETMARK"
	image := imageOS + "\npassword=" + secret + "\n"
	h := holdImage(t, image)
	watchMoves(t)
	r := firstModelled(t, machines.Named(t, "card"))
	if got := r.installs(t, h); got.Status != 409 || len(h.entered) != 0 {
		t.Errorf("an update with the link off = %d after %d requests for its image, want 409 and none", got.Status,
			len(h.entered))
	}
	r.link(t)
	loc := r.started(t, h)
	if state, percent, ended := taskRead(t, r, loc); state != "Running" || percent != 0 || ended {
		t.Errorf("as the image is fetched the Task is %s at %d, ended %v", state, percent, ended)
	}
	r.wantCard(t, "as the image is fetched", booted, "2.0", "7", "40.1")
	if got := r.installs(t, h); got.Status != 503 {
		t.Errorf("another update as the image is fetched = %d, want 503", got.Status)
	}
	h.free()
	for updatesOf(t, r).Runs[1].Phase != update.PhaseApply {
		nodetest.Within(t, moves)
	}
	if state, percent, ended := taskRead(t, r, loc); state != "Completed" || percent != 100 || !ended {
		t.Errorf("once the image has arrived the Task is %s at %d, ended %v, want it completed", state, percent, ended)
	}
	r.wantCard(t, "as it installs", "Installing", "2.0", "7", "40.1")
	if got := r.installs(t, h); got.Status != 503 {
		t.Errorf("another update as it installs = %d, want 503", got.Status)
	}
	r.clk.Advance(installTime + time.Minute)
	r.wantCard(t, "installed", booted, "3.0", "8", "40.1")
	for updatesOf(t, r).Runs[1].Phase != update.PhaseActivate {
		nodetest.Within(t, moves)
	}
	if got := r.Fetch(t, "POST", cardSystem+"/Oem/Synthetic/Cycle", ""); got.Status/100 != 2 {
		t.Fatalf("a cycle = %d %s", got.Status, got.Body)
	}
	r.clk.Advance(time.Minute)
	r.wantCard(t, "cycled", booted, "3.0", "8", "41.0")
	for updatesOf(t, r).Runs[1].State != update.RunCompleted {
		nodetest.Within(t, moves)
	}
	if got, want := updatesOf(t, r).Runs[1].SHA256, fmt.Sprintf("%x", sha256.Sum256([]byte(image))); got != want {
		t.Errorf("the run is of the digest %s, want that of the whole, %s", got, want)
	}
	updates, _ := json.Marshal(updatesOf(t, r))
	for _, shown := range []string{string(r.Fetch(t, "GET", loc).Body), string(updates), snapshotOf(t, r.n)} {
		if strings.Contains(shown, secret) {
			t.Errorf("what was joined to the image is shown in %d bytes", len(shown))
		}
	}
}

// A target that stands for all that an image for the computer sets takes the whole of it, and one that stands for the firmware
// that it shows takes that alone.
func TestCardInstalledByTarget(t *testing.T) {
	for target, want := range map[string][3]string{"OS": {"3.0", "8", "41.0"}, "Loader": {"2.0", "8", "40.1"}} {
		t.Run(target, func(t *testing.T) {
			h := holdImage(t, imageOS)
			h.free()
			r := cardLinked(t)
			got := r.Fetch(t, "POST", simpleOf(t, r), fmt.Sprintf(`{"ImageURI":"https://%s/x","Targets":["%s%s"]}`, h.host,
				"/redfish/v1/UpdateService/FirmwareInventory/", target))
			if got.Status != 202 {
				t.Fatalf("a SimpleUpdate = %d %s, want 202", got.Status, got.Body)
			}
			runOf(t, r, update.RunRunning, update.PhaseApply)
			r.clk.Advance(installTime + time.Minute)
			if got := r.Fetch(t, "POST", cardSystem+"/Oem/Synthetic/Cycle", ""); got.Status/100 != 2 {
				t.Fatalf("a cycle = %d %s", got.Status, got.Body)
			}
			r.clk.Advance(time.Minute)
			r.wantCard(t, "installed and cycled", booted, want[0], want[1], want[2])
		})
	}
}

// A refusal that states arguments has them in its message, and none of the request's own.
func TestCardRefusesInWords(t *testing.T) {
	r := cardLinked(t)
	got := r.Fetch(t, "POST", simpleOf(t, r), `{"ImageURI":"https://192.0.2.1/x","Targets":["/redfish/v1/Managers/1"]}`)
	var body struct {
		Error struct {
			Info []struct {
				Message     string
				MessageArgs []string
			} `json:"@Message.ExtendedInfo"`
		} `json:"error"`
	}
	if err := json.Unmarshal(got.Body, &body); err != nil || got.Status != 400 || len(body.Error.Info) != 1 {
		t.Fatalf("an update of what is no target = %d %s, want 400 and one message", got.Status, got.Body)
	}
	if i := body.Error.Info[0]; i.Message != "The requested resource of type 'Firmware' named 'target' was not found." ||
		!slices.Equal(i.MessageArgs, []string{"Firmware", "target"}) {
		t.Errorf("the message is %q of %q, want its stated arguments in it", i.Message, i.MessageArgs)
	}
}

// A card in the mode that keeps its computer from running is updated as in the other, and the computer runs nothing after.
func TestCardInstalledInItsMode(t *testing.T) {
	h := holdImage(t, imageOS)
	r := cardLinked(t)
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/choose",
		`{"component":"card","choice":"mode","slot":"active","value":"Plain"}`)
	r.started(t, h)
	h.free()
	runOf(t, r, update.RunRunning, update.PhaseApply)
	r.wantCard(t, "as it installs", "Installing", "2.0", "7", "40.1")
	r.clk.Advance(installTime)
	runOf(t, r, update.RunRunning, update.PhaseActivate)
	r.wantCard(t, "installed", "None", "3.0", "8", "40.1")
}

// followed has the card's Task run until its images are active.
var followed = machines.Replace(cardSet, "      completes: transferred\n", "")

// plainly has the card's update service state no phases, and atOnce has it fetch an image before it answers too.
var (
	plainly = []machines.Change{followed, machines.Replace(cardSet, "    phases: {transfer: {messages: [Transferring]}}\n", ""),
		machines.Replace(cardSet, "        Transferring: {message: The image is on its way.}\n", "")}
	atOnce = append(slices.Clone(plainly), machines.Replace(cardSet, ", background: true", ""))
)

// A set that states no phases has an image that installs the computer followed to its end too, by either way of fetching it.
func TestCardInstalledInNoPhases(t *testing.T) {
	for name, changes := range map[string][]machines.Change{"in the background": plainly, "before the answer": atOnce} {
		installing := func(t *testing.T) (*replay, string) {
			h := holdImage(t, imageOS)
			h.free()
			r := cardLinked(t, changes...)
			loc := r.started(t, h)
			runOf(t, r, update.RunRunning, update.PhaseApply)
			if state, percent, ended := taskRead(t, r, loc); state != "Running" || percent != 50 || ended {
				t.Errorf("as it installs the Task is %s at %d, ended %v, want it running at 50", state, percent, ended)
			}
			if got := r.installs(t, h); got.Status != 503 {
				t.Errorf("another update as it installs = %d, want 503", got.Status)
			}
			return r, loc
		}
		t.Run(name+", to the cycle that its last image waits for", func(t *testing.T) {
			r, loc := installing(t)
			r.clk.Advance(installTime + time.Minute)
			runOf(t, r, update.RunRunning, update.PhaseActivate)
			r.wantCard(t, "installed", booted, "3.0", "8", "40.1")
			if got := r.Fetch(t, "POST", cardSystem+"/Oem/Synthetic/Cycle", ""); got.Status/100 != 2 {
				t.Fatalf("a cycle = %d %s", got.Status, got.Body)
			}
			runOf(t, r, update.RunCompleted, update.PhaseDone)
			if state, percent, ended := taskRead(t, r, loc); state != "Completed" || percent != 100 || !ended {
				t.Errorf("cycled the Task is %s at %d, ended %v, want it completed", state, percent, ended)
			}
		})
		t.Run(name+", to a cut", func(t *testing.T) {
			r, loc := installing(t)
			if got := r.Fetch(t, "POST", cardSystem+"/Actions/ComputerSystem.Reset",
				`{"ResetType":"ForceRestart"}`); got.Status/100 != 2 {
				t.Fatalf("a reset = %d %s", got.Status, got.Body)
			}
			run := runOf(t, r, update.RunInterrupted, update.PhaseApply)
			want := update.Outcome{Component: "card", Firmware: "nic", Result: "fallback"}
			if run.Outcome == nil || *run.Outcome != want {
				t.Errorf("the run ended by %+v, want %+v", run.Outcome, want)
			}
			if state, _, ended := taskRead(t, r, loc); state != "Exception" || !ended {
				t.Errorf("cut the Task is %s, ended %v, want its exception", state, ended)
			}
		})
	}
}

// A machine that does not take the image that has arrived ends the update, which the Task shows only where it still runs. A set
// of no phases gives the client the family's form of the refusal: as the answer, or in the Task that it was answered with.
func TestCardRefusesInstall(t *testing.T) {
	type refused struct {
		status int
		by     string
	}
	inTransition, otherwise := refused{409, "ResourceInUse"}, refused{500, "GeneralError"}
	for name, before := range map[string]func(*testing.T, *replay){
		"another image being installed": func(t *testing.T, r *replay) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/install",
				`{"computer":"host","images":[{"component":"disk","firmware":"os","version":"9"}]}`)
		},
		"a computer in a transition": func(t *testing.T, r *replay) {
			if got := r.Fetch(t, "POST", cardSystem+"/Actions/ComputerSystem.Reset",
				`{"ResetType":"GracefulShutdown"}`); got.Status/100 != 2 {
				t.Fatalf("a shutdown = %d %s", got.Status, got.Body)
			}
			r.clk.Advance(time.Second) // its OS has gone down, and its power goes off
		},
		"a disk that is out": func(t *testing.T, r *replay) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/remove", `{"component":"disk"}`)
		},
	} {
		for want, changes := range map[string][]machines.Change{"Completed": nil, "Exception": {followed}} {
			t.Run(name+", the Task "+want, func(t *testing.T) {
				h := holdImage(t, imageOS)
				r := cardLinked(t, changes...)
				loc := r.started(t, h)
				before(t, r)
				h.free()
				runOf(t, r, update.RunRefused, update.PhaseApply)
				if state, _, ended := taskRead(t, r, loc); state != want || !ended {
					t.Errorf("the Task is %s, ended %v, want %s", state, ended, want)
				}
				if v := machineAt(t, r.n, "card.nic.applying"); v.Text != "" {
					t.Errorf("the card is given %s, want nothing written", v.Text)
				}
			})
		}
		want := otherwise
		if name == "a computer in a transition" {
			want = inTransition
		}
		t.Run(name+", in no phases", func(t *testing.T) {
			h := holdImage(t, imageOS)
			r := cardLinked(t, plainly...)
			loc := r.started(t, h)
			before(t, r)
			h.free()
			runOf(t, r, update.RunRefused, update.PhaseApply)
			var task struct {
				TaskState string
				Messages  []struct {
					MessageId, Message string
					MessageArgs        *[]string
				}
			}
			testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", loc).Body, &task))
			if m := task.Messages; task.TaskState != "Exception" || len(m) != 1 || !strings.HasPrefix(m[0].MessageId, "Base.") ||
				!strings.HasSuffix(m[0].MessageId, "."+want.by) || m[0].Message == "" || m[0].MessageArgs == nil {
				t.Errorf("the Task is %+v, want an exception that says %s", task, want.by)
			}
		})
		t.Run(name+", before the answer", func(t *testing.T) {
			h := holdImage(t, imageOS)
			h.free()
			r := cardLinked(t, atOnce...)
			before(t, r)
			if got := r.installs(t, h); got.Status != want.status || !strings.Contains(string(got.Body), want.by) {
				t.Errorf("the update = %d %s, want %d and %s", got.Status, got.Body, want.status, want.by)
			}
			runOf(t, r, update.RunRefused, update.PhaseApply)
		})
	}
}

// What an install leaves waiting for a cycle, the controller makes the cycle for where its set says so, and else waits for in the
// state that the set gives the Task.
func TestCardInstallActivated(t *testing.T) {
	const phases = "    phases: {transfer: {messages: [Transferring]}"
	t.Run("the controller cycles the computer by itself", func(t *testing.T) {
		h := holdImage(t, imageOS)
		r := cardLinked(t, machines.Replace(cardSet, phases, phases+", activate: {resets: [dc-cycle]}"))
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/input", `{"signal":"card.asserted","value":"1"}`)
		r.started(t, h)
		h.free()
		runOf(t, r, update.RunRunning, update.PhaseApply)
		r.clk.Advance(installTime)
		runOf(t, r, update.RunCompleted, update.PhaseDone)
		r.clk.Advance(time.Minute)
		r.wantCard(t, "cycled by the controller", booted, "3.0", "8", "41.0")
	})
	t.Run("the controller cycles the computer as the install ends, in an advance that goes past it", func(t *testing.T) {
		h := holdImage(t, imageOS)
		r := cardLinked(t, machines.Replace(cardSet, phases, phases+", activate: {resets: [dc-cycle]}"))
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/input", `{"signal":"card.asserted","value":"1"}`)
		r.started(t, h)
		h.free()
		runOf(t, r, update.RunRunning, update.PhaseApply)
		began := r.n.Machine().View().Now()
		adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"1h"}`)
		var at []time.Duration
		batches, _, _ := r.n.Machine().Events(0)
		for _, b := range batches {
			if a, ok := b.Cause.Act.(machine.Reset); ok && a.Class == machine.DCCycle && b.Cause.From.Kind == machine.Controller {
				at = append(at, b.At.Sub(began))
			}
		}
		if !slices.Equal(at, []time.Duration{installTime}) {
			t.Errorf("the computer was cycled %v after the install began, want it once, after %v", at, installTime)
		}
	})
	t.Run("the Task shows that it waits", func(t *testing.T) {
		h := holdImage(t, imageOS)
		r := cardLinked(t, followed, machines.Replace(cardSet, phases, phases+", activate: {state: Pending}"))
		loc := r.started(t, h)
		h.free()
		runOf(t, r, update.RunRunning, update.PhaseApply)
		r.clk.Advance(installTime)
		runOf(t, r, update.RunRunning, update.PhaseActivate)
		if state, percent, _ := taskRead(t, r, loc); state != "Pending" || percent != 75 {
			t.Errorf("installed the Task is %s at %d, want it pending at 75", state, percent)
		}
	})
}

// An install is the machine's: a reset of the controller loses the Task, and a restore the update, and it goes on.
func TestCardInstallGoesOn(t *testing.T) {
	installing := func(t *testing.T) (*replay, string) {
		h := holdImage(t, imageOS)
		r := cardLinked(t)
		loc := r.started(t, h)
		h.free()
		runOf(t, r, update.RunRunning, update.PhaseApply)
		return r, loc
	}
	t.Run("past a reset of the controller", func(t *testing.T) {
		r, loc := installing(t)
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		r.clk.Advance(time.Minute)
		if got := r.Fetch(t, "GET", loc); got.Status != 404 {
			t.Errorf("the Task after the reset = %d, want it gone", got.Status)
		}
		r.clk.Advance(installTime)
		runOf(t, r, update.RunRunning, update.PhaseActivate)
		r.wantCard(t, "installed", booted, "3.0", "8", "40.1")
	})
	t.Run("past a restore, which leaves the controller free for an update that the machine then refuses", func(t *testing.T) {
		r, _ := installing(t)
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
		runOf(t, r, update.RunAbandoned, update.PhaseApply)
		again := holdImage(t, imageOS)
		loc := r.started(t, again)
		again.free()
		for updatesOf(t, r).Runs[1].State != update.RunRefused {
			nodetest.Within(t, moves)
		}
		if state, _, _ := taskRead(t, r, loc); state != "Completed" {
			t.Errorf("the Task is %s, want it completed", state)
		}
		r.clk.Advance(installTime + time.Minute)
		r.wantCard(t, "installed", booted, "3.0", "8", "40.1")
	})
}

// A fetch in the background ends with whatever ends its controller, though no request of a client's waits for it.
func TestBackgroundFetchEnds(t *testing.T) {
	const fetch = "    fetch: {protocols: [HTTP, HTTPS], limit: 1m"
	const levelSet = "platforms/uplevels/controllers/bmc/L%d.yaml"
	for name, end := range map[string]func(*testing.T, *replay, func(*testing.T)){
		"a reset of the controller": func(t *testing.T, r *replay, _ func(*testing.T)) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		},
		"a move to another level": func(t *testing.T, r *replay, _ func(*testing.T)) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		},
		"a restore": func(t *testing.T, r *replay, _ func(*testing.T)) {
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
		},
		"a crash": func(t *testing.T, r *replay, _ func(*testing.T)) {
			addr := r.n.RedfishAddr().String()
			scheduled(t, r.n, "1m", "clock-scale", scaleAct(2))
			panicsAfter(t, 1, "admin", 1) // past the advance, in the act
			advancedBy(t, r.n, "1m")
			servingAgain(t, addr)
		},
		"the node's end": func(t *testing.T, _ *replay, stop func(*testing.T)) { stop(t) },
	} {
		t.Run(name, func(t *testing.T) {
			watchMoves(t)
			h := holdImage(t, imageGood)
			cfg := levelRig(t, "uplevels", machines.Replace(fmt.Sprintf(levelSet, 1), fetch, fetch+", background: true"),
				machines.Replace(fmt.Sprintf(levelSet, 2), fetch, fetch+", background: true"))
			clk := clock.NewDriven(epoch)
			n, stop := servingStoppable(t, cfg, clk)
			r := &replay{Replay: nodetest.ReplayAt(t, n.RedfishAddr().String()), n: n, clk: clk, store: cfg.Capture,
				start: cfg.Rig}
			got := r.Fetch(t, "POST", simpleOf(t, r), fmt.Sprintf(`{"ImageURI":"https://%s/x"}`, h.host))
			if got.Status != 202 {
				t.Fatalf("a SimpleUpdate = %d %s, want 202", got.Status, got.Body)
			}
			nodetest.Within(t, h.entered)
			end(t, r, stop)
			nodetest.Within(t, h.gone)
			update.Unwatched()
			for _, slot := range []string{statekey.Pending, statekey.Applying} {
				if v, held := n.Machine().View().Value(statekey.Slot("bios", "fw", slot)); held {
					t.Errorf("the BIOS is given %s, want nothing", v.Text)
				}
			}
			if name != "the node's end" {
				runOf(t, r, update.RunAbandoned, update.PhaseTransfer)
			}
		})
	}
}
