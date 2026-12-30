// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/cloudinit"
	"github.com/sineferro/tyto/machine/vm"
)

const (
	chassisAt  = "/redfish/v1/Chassis/Self"
	seedSecret = "hunter2" //nolint:gosec // made up
)

// seeded is storedRig with a setup from files, by their paths in the directory of the seeds.
func seeded(t *testing.T, files map[string]string) rig {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		at := filepath.Join(dir, name)
		testkit.Must(t, os.MkdirAll(filepath.Dir(at), 0o700))
		testkit.Must(t, os.WriteFile(at, []byte(text), 0o600))
	}
	cfg := storedRig(t)
	cfg.Host.Network = &vm.Network{Setup: dir}
	return cfg
}

func asked(h http.Handler, method, path string) string {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader("why: "+seedSecret)))
	return w.Body.String()
}

// setupWord is what the node's status says of its setup, "" for nothing.
func setupWord(n *Node) string {
	for _, d := range n.Validity().Divergences {
		if d.Kind == hostSetup {
			return d.What
		}
	}
	return ""
}

func TestHostSetup(t *testing.T) {
	t.Run("each node serves its own seed and what is shared, and its machine's data, to its own guest alone", func(t *testing.T) {
		fs := hostsFaked(t)
		nodes := replicasOf(t, seeded(t, map[string]string{"node-2/user_data": "two " + seedSecret,
			"default/user_data": "shared", "default/files/x": "file"}), "lab")
		got := fs.opened()
		if len(got) != 2 {
			t.Fatalf("opened %d hosts", len(got))
		}
		for i, want := range []string{"shared", "two " + seedSecret} {
			h := got[i].cfg.Setup
			if user := asked(h, "GET", "/openstack/latest/user_data"); user != want {
				t.Errorf("node %d serves %q, want %q", i+1, user, want)
			}
			if x := asked(h, "GET", "/files/x"); x != "file" {
				t.Errorf("node %d serves the shared file as %q", i+1, x)
			}
			var meta struct {
				UUID, Name string
				MACs       []string
			}
			testkit.Must(t, json.Unmarshal([]byte(asked(h, "GET", "/openstack/latest/meta_data.json")), &meta))
			id := got[i].cfg.Identity()
			if meta.UUID != id.UUID || id.UUID == "" || meta.Name != []string{"node-1", "node-2"}[i] ||
				len(meta.MACs) != len(got[i].cfg.Cards) {
				t.Errorf("node %d is told %+v, and its firmware %+v", i+1, meta, id)
			}
		}
		asked(got[1].cfg.Setup, "POST", "/failed")
		if a, b := setupWord(nodes[0].n), setupWord(nodes[1].n); a != cloudinit.Taken || b != cloudinit.Failed {
			t.Errorf("the nodes say %q and %q", a, b)
		}
		for _, n := range nodes {
			if text := adminOf(t, n.n, "GET", "/admin/v1/status"); strings.Contains(text, seedSecret) {
				t.Error("the status holds something of a seed or a report")
			}
		}
	})
	t.Run("the asset tag is cloud-init's for the guest, and in Redfish on the chassis that the guest shows",
		func(t *testing.T) {
			cfg := seeded(t, map[string]string{"default/user_data": "u"})
			fs := hostsFaked(t)
			r := modelServed(t, cfg)
			identity := fs.opened()[0].cfg.Identity
			var chassis struct{ AssetTag, SerialNumber string }
			testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", chassisAt).Body, &chassis))
			if got := identity(); got.ChassisAsset != cloudinit.AssetTag || got.ChassisSerial != "CHS-77" ||
				chassis.AssetTag != cloudinit.AssetTag || chassis.SerialNumber != "CHS-77" {
				t.Errorf("the guest has %+v, and Redfish %+v", got, chassis)
			}
			var other struct{ AssetTag string }
			testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", "/redfish/v1/Chassis/Other").Body, &other))
			if other.AssetTag != "tag 8" {
				t.Errorf("another chassis has %q", other.AssetTag)
			}
		})
	t.Run("a move to another bundle keeps cloud-init's tag in Redfish", func(t *testing.T) {
		cfg := levelRig(t, "levels", machines.Replace(levelsFile, "Model: LEVELS-BOARD}",
			"Model: LEVELS-BOARD, AssetTag: tag 9}"),
			machines.Replace(levelsFile, "      Model: LEVELS-SYSTEM\n",
				"      Links: {Chassis: [{\"@odata.id\": "+chassisAt+"}]}\n"))
		cfg.Host = seeded(t, map[string]string{"default/user_data": "u"}).Host
		hostsFaked(t)
		r := modelServed(t, cfg)
		for _, bundle := range []string{"b1", "b2"} {
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`)
			if body := string(r.Fetch(t, "GET", chassisAt).Body); !strings.Contains(body, cloudinit.AssetTag) {
				t.Errorf("at %s Redfish shows %s", bundle, body)
			}
		}
	})
	t.Run("the guest is told where its machine stands, as the node shows it", func(t *testing.T) {
		cfg := trayRig(t, map[string]string{"slot": "12"})
		cfg.Host = seeded(t, map[string]string{"default/user_data": "u"}).Host
		fs := hostsFaked(t)
		modelServed(t, cfg)
		meta := asked(fs.opened()[0].cfg.Setup, "GET", "/openstack/latest/meta_data.json")
		if !strings.Contains(meta, `"place":{"rack":"R1","slot":12}`) {
			t.Errorf("it is told %s", meta)
		}
	})
	t.Run("a client that writes the tag changes it in Redfish, and not for the guest", func(t *testing.T) {
		const chassis = "/redfish/v1/Chassis/1"
		cfg := levelRig(t, "counted", append(taggable(countedFile, chassis, countedSet,
			"stored-settings: {resources: [/redfish/v1/Managers/1]}"), machines.Replace(countedFile,
			"      Name: System\n      Links: {",
			"      Name: System\n      Links: {Chassis: [{\"@odata.id\": "+chassis+"}], "))...)
		cfg.Host = seeded(t, map[string]string{"default/user_data": "u"}).Host
		fs := hostsFaked(t)
		r := modelServed(t, cfg)
		if got := r.Fetch(t, "PATCH", chassis, `{"AssetTag":"rack 9"}`); got.Status/100 != 2 {
			t.Fatalf("the write: %d %s", got.Status, got.Body)
		}
		if body := string(r.Fetch(t, "GET", chassis).Body); !strings.Contains(body, "rack 9") {
			t.Errorf("Redfish shows %s", body)
		}
		if got := fs.opened()[0].cfg.Identity().ChassisAsset; got != cloudinit.AssetTag {
			t.Errorf("the guest has %q", got)
		}
	})
	t.Run("a node without a setup has no word of one", func(t *testing.T) {
		cfg := storedRig(t)
		cfg.Host.Network = &vm.Network{}
		fs := hostsFaked(t)
		n := modelServed(t, cfg).n
		if w := setupWord(n); w != "" || fs.opened()[0].cfg.Setup != nil {
			t.Errorf("it says %q", w)
		}
	})
	t.Run("a machine without a seed, and one with a seed that cannot be read, refuse the start in words with none of it",
		func(t *testing.T) {
			for file, want := range map[string]string{"node-9/user_data": "no user_data",
				"node-1/vendor_data.json": "vendor_data.json: not valid JSON"} {
				cfg := seeded(t, map[string]string{file: seedSecret})
				hostsFaked(t)
				_, err := cfg.New(t, clock.NewDriven(epoch))
				if _, ok := errors.AsType[*cloudinit.SeedError](err); !ok || !errors.Is(err, ErrHost) ||
					!strings.Contains(err.Error(), want) || strings.Contains(err.Error(), seedSecret) {
					t.Errorf("%s: %v", file, err)
				}
			}
		})
	t.Run("what the VM warns of is in the log, with the node", func(t *testing.T) {
		cfg := storedRig(t)
		var log guardedBuffer
		cfg.Log = &log
		fs := hostsFaked(t)
		modelServed(t, cfg)
		fs.opened()[0].cfg.Warn("the words")
		if !slices.Contains(strings.Split(log.String(), "\n"), "node 1: the words") {
			t.Errorf("the log is %q", log.String())
		}
	})
}
