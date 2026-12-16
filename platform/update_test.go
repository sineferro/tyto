// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/platform"
)

const (
	sumA   = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	sumB   = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	header = "apiVersion: tyto/v1\nkind: Images\nimages:\n"
)

func TestFirmwareUpdateParameters(t *testing.T) {
	const refusals = "refusals: {bad: {now: {status: 400, form: redfish, messageId: PropertyValueNotInList}}, " +
		"late: {task: {phase: verify, messages: [ImageVerificationFailed]}}}"
	t.Run("T-MODEL-352", func(t *testing.T) {
		for _, c := range []struct {
			name, params string
			loads        bool
		}{
			{"no parameters", "{}", true},
			{"every parameter", "{maxImage: 1048576, task: {collection: /redfish/v1/TaskService/Tasks, " +
				"type: '#Task.v1_4_3.Task'}, " + refusals + ", mismatch: late, busy: bad, tooLarge: bad}", true},
			{"a bound at the most", "{maxImage: 4294967296}", true},
			{"a refusal that is an answer or a Task", "{" + refusals + "}", true},
			{"a bound below none", "{maxImage: -1}", false},
			{"a bound past the most", "{maxImage: 4294967297}", false},
			{"a Task collection outside the service", "{task: {collection: /elsewhere}}", false},
			{"a Task collection that is no path", "{task: {collection: 'x y'}}", false},
			{"a Task type that is none", "{task: {type: Task}}", false},
			{"a form named that is not stated", "{" + refusals + ", mismatch: nowhere}", false},
			{"a name with no refusals at all", "{busy: bad}", false},
			{"a refusal of neither shape", "{refusals: {bad: {}}}", false},
			{"a refusal of both", "{refusals: {bad: {now: {status: 400, form: empty}, task: {phase: verify}}}}", false},
			{"an answer of a status that is none", "{refusals: {bad: {now: {status: 99, form: empty}}}}", false},
			{"an answer in the page form", "{refusals: {bad: {now: {status: 400, form: page}}}}", false},
			{"an answer that redirects", "{refusals: {bad: {now: {status: 307, form: empty, location: https}}}}", false},
			{"a Task that ends in no phase of an update", "{refusals: {bad: {task: {phase: lunch}}}}", false},
			{"a message that is no name", "{refusals: {bad: {task: {phase: verify, messages: ['a b']}}}}", false},
			{"nine messages", "{refusals: {bad: {task: {phase: verify, messages: [a, b, c, d, e, f, g, h, i]}}}}", false},
			{"an unknown parameter", "{maxBytes: 1}", false},
			{"a fetch of both protocols", "{fetch: {protocols: [HTTP, HTTPS]}}", true},
			{"a fetch of one protocol and a limit", "{fetch: {protocols: [HTTPS], limit: 30m}}", true},
			{"a fetch with its failure form", "{" + refusals + ", fetch: {protocols: [HTTP]}, fetchFailed: bad}", true},
			{"a fetch of no protocols", "{fetch: {protocols: []}}", false},
			{"a fetch that names none", "{fetch: {}}", false},
			{"a fetch of a protocol it cannot read", "{fetch: {protocols: [HTTPS, FTP]}}", false},
			{"a fetch of a protocol twice", "{fetch: {protocols: [HTTP, HTTP]}}", false},
			{"a fetch whose protocol is in the wrong case", "{fetch: {protocols: [https]}}", false},
			{"a fetch limit past the most", "{fetch: {protocols: [HTTP], limit: 30m1s}}", false},
			{"a fetch limit below none", "{fetch: {protocols: [HTTP], limit: -1s}}", false},
			{"a fetch limit that is no duration", "{fetch: {protocols: [HTTP], limit: soon}}", false},
			{"a fetch with an unknown member", "{fetch: {protocols: [HTTP], retries: 2}}", false},
			{"a failure form that is not stated", "{" + refusals + ", fetch: {protocols: [HTTP]}, fetchFailed: nowhere}", false},
			{"a failure form with no fetch", "{" + refusals + ", fetchFailed: bad}", false},
		} {
			t.Run(c.name, func(t *testing.T) {
				p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith("{firmware-update: " + c.params + "}")}), b1)
				if c.loads != (err == nil) {
					t.Fatalf("Load = %v; want it to load: %v", err, c.loads)
				}
				if err != nil && !errors.Is(err, platform.ErrMalformed) {
					t.Errorf("refused as %v, want malformed", err)
				}
				if c.loads && p.Sets["bmc"].Capabilities.FirmwareUpdate == nil {
					t.Error("loaded with the capability off")
				}
			})
		}
		t.Run("the parameters are read as written", func(t *testing.T) {
			p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith("{firmware-update: {maxImage: 7, " + refusals +
				", busy: bad}}")}), b1)
			if err != nil {
				t.Fatal(err)
			}
			f := p.Sets["bmc"].Capabilities.FirmwareUpdate
			if f.Fetch != nil {
				t.Errorf("a fetch where none is written: %+v", f.Fetch)
			}
			late := f.Refusals["late"].Task
			if f.MaxImage != 7 || f.Busy != "bad" || f.Refusals["bad"].Now.Status != 400 || late.Phase != "verify" ||
				len(late.Messages) != 1 {
				t.Errorf("read %+v", f)
			}
		})
	})
}

func TestFirmwareUpdateTargets(t *testing.T) {
	const refusals = "refusals: {bad: {now: {status: 400, form: redfish, messageId: PropertyValueNotInList}}}"
	t.Run("a set honours targets only in a refusal form it states", func(t *testing.T) {
		for _, c := range []struct {
			name, params, want string
			loads              bool
		}{
			{"targets honoured, in a form stated", "{" + refusals + ", targets: bad}", "bad", true},
			{"nothing stated", "{" + refusals + "}", "", true},
			{"a form that is not stated", "{" + refusals + ", targets: nowhere}", "", false},
			{"a form with no refusals at all", "{targets: bad}", "", false},
		} {
			t.Run(c.name, func(t *testing.T) {
				p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith("{firmware-update: " + c.params + "}")}), b1)
				if c.loads != (err == nil) {
					t.Fatalf("Load = %v; want it to load: %v", err, c.loads)
				}
				if err != nil {
					if !errors.Is(err, platform.ErrMalformed) {
						t.Errorf("refused as %v, want malformed", err)
					}
					return
				}
				if got := p.Sets["bmc"].Capabilities.FirmwareUpdate.Targets; got != c.want {
					t.Errorf("targets read as %q, want %q", got, c.want)
				}
			})
		}
	})
}

func TestFirmwareUpdatePhases(t *testing.T) {
	for _, c := range []struct {
		name, phases string
		loads        bool
	}{
		{"none stated", "", true},
		{"empty", "{}", false},
		{"stating only times of none", "{verify: {for: 0s}, apply: {for: 0s}}", false},
		{"every phase", "{transfer: {messages: [A.1]}, verify: {for: 10s, messages: [B.1]}, " +
			"apply: {for: 2m, messages: [C.1]}, activate: {messages: [D.1]}}", true},
		{"timings at the most", "{verify: {for: 1h}, apply: {for: 1h}}", true},
		{"a verify of no time", "{verify: {for: 0s}, apply: {for: 1s}}", true},
		{"a verify past the most", "{verify: {for: 1h1s}}", false},
		{"an apply past the most", "{apply: {for: 61m}}", false},
		{"a verify below none", "{verify: {for: -1s}}", false},
		{"an apply that is no duration", "{apply: {for: soon}}", false},
		{"a transfer that takes time", "{transfer: {for: 1s}}", false},
		{"an activate that takes time", "{activate: {for: 1s}}", false},
		{"a phase that is none", "{unpack: {for: 1s}}", false},
		{"a message that is no name", "{verify: {messages: ['a b']}}", false},
		{"eight messages over the phases", "{transfer: {messages: [a, b]}, verify: {messages: [c, d]}, " +
			"apply: {messages: [e, f]}, activate: {messages: [g, h]}}", true},
		{"nine messages over the phases", "{transfer: {messages: [a, b]}, verify: {messages: [c, d]}, " +
			"apply: {messages: [e, f]}, activate: {messages: [g, h, i]}}", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			params := "{}"
			if c.phases != "" {
				params = "{phases: " + c.phases + "}"
			}
			p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith("{firmware-update: " + params + "}")}), b1)
			if c.loads != (err == nil) {
				t.Fatalf("Load = %v; want it to load: %v", err, c.loads)
			}
			if err != nil && !errors.Is(err, platform.ErrMalformed) {
				t.Errorf("refused as %v, want malformed", err)
			}
			if c.loads && (p.Sets["bmc"].Capabilities.FirmwareUpdate.Phases != nil) != (c.phases != "") {
				t.Errorf("phases read as %+v for %q", p.Sets["bmc"].Capabilities.FirmwareUpdate.Phases, c.phases)
			}
		})
	}
	t.Run("the phases are read as written", func(t *testing.T) {
		p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith("{firmware-update: {phases: {transfer: " +
			"{messages: [A.1]}, verify: {for: 10s, messages: [B.1, B.2]}, apply: {for: 2m}}}}")}), b1)
		if err != nil {
			t.Fatal(err)
		}
		ph := p.Sets["bmc"].Capabilities.FirmwareUpdate.Phases
		if !slices.Equal(ph.Transfer.Messages, []string{"A.1"}) || ph.Verify.For != 10*time.Second ||
			!slices.Equal(ph.Verify.Messages, []string{"B.1", "B.2"}) || ph.Apply.For != 2*time.Minute ||
			len(ph.Apply.Messages) != 0 || len(ph.Activate.Messages) != 0 {
			t.Errorf("read %+v", ph)
		}
	})
}

func TestFirmwareRuleOutcomes(t *testing.T) {
	const rule = "  gpu.fw: {realisedBy: ac-cycle}"
	t.Run("T-MODEL-362", func(t *testing.T) {
		for _, c := range []struct {
			name, rule string
			loads      bool
		}{
			{"no outcome keys", "{realisedBy: ac-cycle}", true},
			{"an apply time", "{realisedBy: ac-cycle, applyFor: 90s}", true},
			{"an apply time of an hour", "{realisedBy: ac-cycle, applyFor: 1h}", true},
			{"fallback", "{realisedBy: ac-cycle, interrupted: fallback}", true},
			{"dark", "{realisedBy: ac-cycle, interrupted: dark}", true},
			{"recovery with its text", "{realisedBy: ac-cycle, interrupted: recovery, recovery: BOOT-1}", true},
			{"all three", "{realisedBy: ac-cycle, applyFor: 5s, interrupted: recovery, recovery: BOOT-1}", true},
			{"an apply time under the phase's key", "{realisedBy: ac-cycle, apply: 90s}", false},
			{"a text with a control character", "{realisedBy: ac-cycle, interrupted: recovery, recovery: \"BOOT\\t1\"}", false},
			{"an apply time past an hour", "{realisedBy: ac-cycle, applyFor: 61m}", false},
			{"an apply time below none", "{realisedBy: ac-cycle, applyFor: -1s}", false},
			{"an outcome that is none", "{realisedBy: ac-cycle, interrupted: brick}", false},
			{"recovery with no text", "{realisedBy: ac-cycle, interrupted: recovery}", false},
			{"recovery with an empty text", "{realisedBy: ac-cycle, interrupted: recovery, recovery: ''}", false},
			{"a text with no recovery", "{realisedBy: ac-cycle, recovery: BOOT-1}", false},
			{"a text with fallback", "{realisedBy: ac-cycle, interrupted: fallback, recovery: BOOT-1}", false},
			{"a text with dark", "{realisedBy: ac-cycle, interrupted: dark, recovery: BOOT-1}", false},
			{"a text past its bound", "{realisedBy: ac-cycle, interrupted: recovery, recovery: " +
				strings.Repeat("x", 257) + "}", false},
		} {
			t.Run(c.name, func(t *testing.T) {
				hw := with("hardware.yaml", rule, "  gpu.fw: "+c.rule)
				p, err := platform.Load(tree(map[string]string{"hardware.yaml": hw}), b1)
				if c.loads != (err == nil) {
					t.Fatalf("Load = %v; want it to load: %v", err, c.loads)
				}
				if err != nil && !errors.Is(err, platform.ErrMalformed) {
					t.Errorf("refused as %v, want malformed", err)
				}
				if c.loads && p.Hardware.FirmwareRules["gpu.fw"].RealisedBy != "ac-cycle" {
					t.Errorf("rule read as %+v", p.Hardware.FirmwareRules["gpu.fw"])
				}
			})
		}
		t.Run("the keys are read as written", func(t *testing.T) {
			hw := with("hardware.yaml", rule,
				"  gpu.fw: {realisedBy: ac-cycle, applyFor: 90s, interrupted: recovery, recovery: BOOT-1}")
			p, err := platform.Load(tree(map[string]string{"hardware.yaml": hw}), b1)
			if err != nil {
				t.Fatal(err)
			}
			want := platform.FirmwareRule{RealisedBy: "ac-cycle", ApplyFor: 90 * time.Second, Interrupted: "recovery",
				Recovery: "BOOT-1"}
			if got := p.Hardware.FirmwareRules["gpu.fw"]; got != want {
				t.Errorf("read %+v, want %+v", got, want)
			}
		})
	})
}

func TestFirmwareUpdateLock(t *testing.T) {
	const phases = "phases: {verify: {for: 1s}}, busy: busy, refusals: {busy: {now: {status: 409, form: redfish, " +
		"messageId: ResourceInUse}}}"
	const taskBusy = "phases: {verify: {for: 1s}}, busy: busy, refusals: {busy: {task: {phase: transfer}}}"
	for _, c := range []struct {
		name, params string
		loads        bool
		want         []string
	}{
		{"none stated", phases, true, nil},
		{"the manager reset", phases + ", lock: [manager-reset]", true, []string{"manager-reset"}},
		{"both", phases + ", lock: [writes, manager-reset]", true, []string{"writes", "manager-reset"}},
		{"a busy form that is a task, with no lock", taskBusy, true, nil},
		{"empty", phases + ", lock: []", false, nil},
		{"null", phases + ", lock: ~", false, nil},
		{"one twice", phases + ", lock: [writes, writes]", false, nil},
		{"one it cannot lock", phases + ", lock: [reads]", false, nil},
		{"one in another case", phases + ", lock: [Writes]", false, nil},
		{"one that is no text", phases + ", lock: [{writes: true}]", false, nil},
		{"a lock that is no list", phases + ", lock: writes", false, nil},
		{"a lock with no phases", "busy: busy, refusals: {busy: {now: {status: 409, form: redfish, " +
			"messageId: ResourceInUse}}}, lock: [manager-reset]", false, nil},
		{"a lock with no busy form", "phases: {verify: {for: 1s}}, lock: [manager-reset]", false, nil},
		{"a lock whose busy form is a task", taskBusy + ", lock: [manager-reset]", false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith("{firmware-update: {" + c.params + "}}")}), b1)
			if c.loads != (err == nil) {
				t.Fatalf("Load = %v; want it to load: %v", err, c.loads)
			}
			if err != nil {
				if !errors.Is(err, platform.ErrMalformed) {
					t.Errorf("refused as %v, want malformed", err)
				}
				return
			}
			if got := p.Sets["bmc"].Capabilities.FirmwareUpdate.Lock; !slices.Equal(got, c.want) {
				t.Errorf("the lock read as %v, want %v", got, c.want)
			}
		})
	}
}

func TestFirmwareUpdateFetch(t *testing.T) {
	p, err := platform.Load(tree(map[string]string{bmcSet: bmcWith("{firmware-update: {refusals: {bad: {now: {status: 400, " +
		"form: empty}}}, fetch: {protocols: [HTTPS, HTTP], limit: 90s}, fetchFailed: bad}}")}), b1)
	if err != nil {
		t.Fatal(err)
	}
	f := p.Sets["bmc"].Capabilities.FirmwareUpdate
	if f.Fetch == nil || !slices.Equal(f.Fetch.Protocols, []string{"HTTPS", "HTTP"}) || f.Fetch.Limit != 90*time.Second ||
		f.FetchFailed != "bad" {
		t.Errorf("read %+v, want the fetch as written", f)
	}
}

func TestImages(t *testing.T) {
	update := bmcWith("{firmware-update: {refusals: {bad: {now: {status: 400, form: empty}}}}}")
	load := func(images string) (*platform.Platform, error) {
		files := map[string]string{bmcSet: update}
		if images != "" {
			files["images.yaml"] = header + images
		}
		return platform.Load(tree(files), b1)
	}
	t.Run("the images of a tree", func(t *testing.T) {
		for _, c := range []struct {
			name, images string
			err          error
		}{
			{"a tree with no images", "", nil},
			{"an image that sets a version", "  - {sha256: " + sumA + ", sets: {gpu.fw: '2.0'}}\n", nil},
			{"an image that is refused by a form the set states", "  - {sha256: " + sumA + ", refuse: bad}\n", nil},
			{"two images", "  - {sha256: " + sumA + ", sets: {gpu.fw: '2.0'}}\n  - {sha256: " + sumB + ", refuse: bad}\n", nil},
			{"no images", "  []\n", nil},
			{"a digest in upper case", "  - {sha256: " + strings.ToUpper(sumA) + ", refuse: bad}\n", platform.ErrMalformed},
			{"a short digest", "  - {sha256: abc, refuse: bad}\n", platform.ErrMalformed},
			{"a digest of 65 digits", "  - {sha256: " + sumA + "0, refuse: bad}\n", platform.ErrMalformed},
			{"a digest with a prefix", "  - {sha256: x" + sumA + ", refuse: bad}\n", platform.ErrMalformed},
			{"a digest twice", "  - {sha256: " + sumA + ", refuse: bad}\n  - {sha256: " + sumA + ", refuse: bad}\n",
				platform.ErrMalformed},
			{"an image that sets nothing and is not refused", "  - {sha256: " + sumA + "}\n", platform.ErrMalformed},
			{"an image that sets and is refused", "  - {sha256: " + sumA + ", sets: {gpu.fw: '2.0'}, refuse: bad}\n",
				platform.ErrMalformed},
			{"a refusal that is no name", "  - {sha256: " + sumA + ", refuse: 'a b'}\n", platform.ErrMalformed},
			{"a version for no firmware", "  - {sha256: " + sumA + ", sets: {gpu.nothing: '2.0'}}\n", platform.ErrReference},
			{"a version that is empty", "  - {sha256: " + sumA + ", sets: {gpu.fw: ''}}\n", platform.ErrReference},
			{"a refusal the set does not state", "  - {sha256: " + sumA + ", refuse: elsewhere}\n", platform.ErrReference},
			{"an unknown member", "  - {sha256: " + sumA + ", refuse: bad, size: 1}\n", platform.ErrMalformed},
		} {
			t.Run(c.name, func(t *testing.T) {
				p, err := load(c.images)
				if c.err == nil && err != nil || c.err != nil && !errors.Is(err, c.err) {
					t.Fatalf("Load = %v, want %v", err, c.err)
				}
				if err != nil && strings.Contains(err.Error(), "elsewhere") {
					t.Errorf("refused as %v, want fixed words", err)
				}
				if err == nil && c.images != "" && c.images != "  []\n" && len(p.Images.Entries) == 0 {
					t.Error("loaded with no images")
				}
			})
		}
		t.Run("more images than a tree holds", func(t *testing.T) {
			images := func(n int) string {
				var b strings.Builder
				for i := range n {
					fmt.Fprintf(&b, "  - {sha256: %064x, refuse: bad}\n", i+1)
				}
				return b.String()
			}
			if _, err := load(images(64)); err != nil {
				t.Errorf("Load of 64 = %v, want it loaded", err)
			}
			if _, err := load(images(65)); !errors.Is(err, platform.ErrMalformed) {
				t.Errorf("Load of 65 = %v, want malformed", err)
			}
		})
		t.Run("the images are read as written", func(t *testing.T) {
			p, err := load("  - {sha256: " + sumA + ", sets: {gpu.fw: '2.0'}}\n")
			if err != nil {
				t.Fatal(err)
			}
			if e := p.Images.Entries; len(e) != 1 || e[0].SHA256 != sumA || e[0].Sets["gpu.fw"] != "2.0" || e[0].Refuse != "" {
				t.Errorf("read %+v", e)
			}
		})
	})
}

// FuzzImages holds the images file to its word: whatever it holds, the tree loads with at most 64 images, each of a
// digest and exactly one of versions and a refusal the set states, or is refused.
func FuzzImages(f *testing.F) {
	for _, seed := range []string{"  - {sha256: " + sumA + ", sets: {gpu.fw: '2.0'}}\n",
		"  - {sha256: " + sumA + ", refuse: bad}\n",
		"  - {sha256: x, refuse: bad}\n", "  - {sha256: " + sumA + "}\n", "  []\n", "  - {sha256: " + sumA + ", refuse: nope}\n",
		"  - {sha256: " + sumA + ", sets: {nothing: 1}}\n", ""} {
		f.Add(seed)
	}
	update := bmcWith("{firmware-update: {refusals: {bad: {now: {status: 400, form: empty}}}}}")
	f.Fuzz(func(t *testing.T, images string) {
		p, err := platform.Load(tree(map[string]string{bmcSet: update, "images.yaml": header + images}), b1)
		if err != nil {
			if !errors.Is(err, platform.ErrMalformed) && !errors.Is(err, platform.ErrReference) &&
				!errors.Is(err, platform.ErrTooLarge) {
				t.Fatalf("refused as %v, want malformed, a reference or too large", err)
			}
			return
		}
		seen := map[string]bool{}
		for _, e := range p.Images.Entries {
			if seen[e.SHA256] || len(e.SHA256) != 64 || (len(e.Sets) == 0) == (e.Refuse == "") || len(p.Images.Entries) > 64 ||
				e.Refuse != "" && e.Refuse != "bad" {
				t.Fatalf("loaded the image %+v of %d", e, len(p.Images.Entries))
			}
			seen[e.SHA256] = true
		}
	})
}
