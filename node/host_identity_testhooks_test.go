// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/operator"
)

// storedRig is the levels machine with an identity and two chassis the system links, and groups of drives in its storage,
// its identity planted so that a replica has its own, and a host in a virtual machine.
func storedRig(t *testing.T, groups ...[]machines.Drive) rig {
	t.Helper()
	changes := append(machines.Storage(levelsFile, admitted.LevelsSystem, groups...),
		machines.Replace(levelsFile, "      Model: LEVELS-SYSTEM\n", "      Model: LEVELS-SYSTEM\n"+
			"      Manufacturer: Synthetic Maker\n      SKU: SKU-7\n"+
			"      Links: {Chassis: [{\"@odata.id\": /redfish/v1/Chassis/Self}, {\"@odata.id\": /redfish/v1/Chassis/Other}]}\n"),
		machines.Replace(levelsFile, "body: {Name: Chassis, Model: LEVELS-BOARD}",
			"body: {Name: Chassis, Model: LEVELS-BOARD, Manufacturer: Synthetic Frames, SerialNumber: CHS-77, AssetTag: tag 9}\n"+
				"  - path: /redfish/v1/Chassis/Other\n    style: bmc\n    allow: GET\n    build: Chassis\n    version: v1_29_0\n"+
				"    body: {Name: Other, Manufacturer: Other Frames, SerialNumber: CHS-88, AssetTag: tag 8}"))
	cfg := identified(t, machines.CraftedNamed(t, "levels", changes...))
	cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program", Memory: 512}, Directory: t.TempDir()}
	return cfg
}

// serials are the serials of drives in order.
func serials(ds ...string) []machines.Drive {
	var out []machines.Drive
	for _, s := range ds {
		out = append(out, machines.Drive{Serial: s})
	}
	return out
}

// openedWith is the configuration of the one VM the node of cfg opened.
func openedWith(t *testing.T, cfg rig) vm.Config {
	t.Helper()
	fs := hostsFaked(t)
	modelServed(t, cfg)
	got := fs.opened()
	if len(got) != 1 {
		t.Fatalf("opened %d hosts", len(got))
	}
	return got[0].cfg
}

func TestHostIdentity(t *testing.T) {
	t.Run("T-HOST-060", func(t *testing.T) {
		t.Run("the VM is opened with what Redfish shows of the system and of the first chassis it links", func(t *testing.T) {
			cfg := storedRig(t)
			fs := hostsFaked(t)
			r := modelServed(t, cfg)
			got := fs.opened()[0].cfg.Identity()
			var sys struct{ Manufacturer, Model, SerialNumber, UUID, SKU string }
			testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", admitted.LevelsSystem).Body, &sys))
			want := vm.Identity{Manufacturer: sys.Manufacturer, Product: sys.Model, Serial: sys.SerialNumber, UUID: sys.UUID,
				SKU: sys.SKU, ChassisManufacturer: "Synthetic Frames", ChassisSerial: "CHS-77", ChassisAsset: "tag 9"}
			if got != want || got.Manufacturer != "Synthetic Maker" || got.Serial != plantedSystemSerial ||
				got.UUID != plantedUUID {
				t.Errorf("identity %+v, want %+v", got, want)
			}
		})
		t.Run("each replica has the identity its own tree serves", func(t *testing.T) {
			fs := hostsFaked(t)
			nodes := replicasOf(t, storedRig(t), "lab")
			got := fs.opened()
			if len(got) != 2 {
				t.Fatalf("opened %d hosts", len(got))
			}
			for i, r := range nodes {
				var sys struct{ SerialNumber, UUID string }
				testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", admitted.LevelsSystem).Body, &sys))
				if id := got[i].cfg.Identity(); id.Serial != sys.SerialNumber || id.UUID != sys.UUID {
					t.Errorf("replica %d serves %+v and its VM was given %q and %q", i+1, sys, id.Serial, id.UUID)
				}
			}
			a, b := got[0].cfg.Identity(), got[1].cfg.Identity()
			if a.Serial == b.Serial || a.UUID == b.UUID || a.Product != b.Product {
				t.Errorf("replicas %+v and %+v: want the serial and UUID each its own and the model the same", a, b)
			}
		})
		t.Run("a system that shows none of it, and links no chassis, gives none", func(t *testing.T) {
			if got := openedWith(t, hostCfg(t)).Identity(); got != (vm.Identity{Product: "LEVELS-SYSTEM"}) {
				t.Errorf("identity %+v, want the model alone", got)
			}
		})
	})
	t.Run("T-HOST-061", func(t *testing.T) {
		t.Run("a disk for each drive the storage lists, in the order of the links, across its resources", func(t *testing.T) {
			cfg := openedWith(t, storedRig(t, serials("A-1", "A-2"), serials("B-1")))
			if want := []string{"A-1", "A-2", "B-1"}; !slices.Equal(cfg.Disks, want) {
				t.Errorf("disks %q, want %q", cfg.Disks, want)
			}
		})
		t.Run("an absent drive, and one the tree lacks, are no disk; one without a serial is a disk", func(t *testing.T) {
			cfg := openedWith(t, storedRig(t, []machines.Drive{{Serial: "A-1"}, {Serial: "A-2", Absent: true},
				{Serial: "A-3", Unserved: true}, {}, {Serial: "A-5"}}))
			if want := []string{"A-1", "", "A-5"}; !slices.Equal(cfg.Disks, want) {
				t.Errorf("disks %q, want %q", cfg.Disks, want)
			}
		})
		t.Run("a drive that two storage resources list is one disk, where it is listed first", func(t *testing.T) {
			shared := machines.Drive{At: admitted.LevelsSystem + "/Storage/1/Drives/1"}
			cfg := openedWith(t, storedRig(t, serials("A-1", "A-2"), []machines.Drive{shared, {Serial: "B-1"}}))
			if want := []string{"A-1", "A-2", "B-1"}; !slices.Equal(cfg.Disks, want) {
				t.Errorf("disks %q, want %q", cfg.Disks, want)
			}
		})
		t.Run("drives behind as many empty bays as the VM holds disks are disks", func(t *testing.T) {
			bays := slices.Repeat([]machines.Drive{{Serial: "GONE", Absent: true}}, vm.MaxDisks)
			cfg := openedWith(t, storedRig(t, append(bays, serials("A-1", "A-2")...)))
			if want := []string{"A-1", "A-2"}; !slices.Equal(cfg.Disks, want) {
				t.Errorf("disks %q, want %q", cfg.Disks, want)
			}
		})
		unserved := func(n int) []machines.Drive { return slices.Repeat([]machines.Drive{{Unserved: true}}, n) }
		for _, c := range []struct {
			name   string
			groups [][]machines.Drive
			want   error
		}{
			{"as many links as are followed", [][]machines.Drive{unserved(maxLinks)}, nil},
			{"a storage that lists more", [][]machines.Drive{unserved(maxLinks + 1)}, ErrStorage},
			{"storages that list more between them", [][]machines.Drive{unserved(maxLinks), unserved(1)}, ErrStorage},
			{"a collection of more storages", make([][]machines.Drive, maxLinks+1), ErrStorage},
		} {
			t.Run(c.name, func(t *testing.T) {
				cfg := storedRig(t, c.groups...)
				fs := hostsFaked(t)
				n, err := cfg.New(t, clock.NewDriven(epoch))
				if err == nil {
					n.Close()
				}
				if !errors.Is(err, c.want) || len(fs.opened()) != 0 && c.want != nil {
					t.Errorf("the start = %v with %d hosts opened, want %v", err, len(fs.opened()), c.want)
				}
			})
		}
		t.Run("a model with no storage has no disk", func(t *testing.T) {
			if got := openedWith(t, hostCfg(t)).Disks; len(got) != 0 {
				t.Errorf("disks %q", got)
			}
		})
		t.Run("a model that shows no drive has the disk that its installed system is on", func(t *testing.T) {
			cfg := levelRig(t, "card")
			cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program"}, Directory: t.TempDir()}
			if got := openedWith(t, cfg).Disks; !slices.Equal(got, []string{"disk"}) {
				t.Errorf("disks %q", got)
			}
		})
		// The machine "card" with the drives, and its installed system on the part.
		installed := func(t *testing.T, part string, drives ...machines.Drive) []string {
			t.Helper()
			var changes []machines.Change
			if len(drives) != 0 {
				changes = machines.Storage("machines/card.yaml", admitted.LevelsSystem, drives)
			}
			changes = append(changes, machines.Replace("platforms/card/hardware.yaml",
				"install: {part: disk", "install: {part: "+part))
			cfg := levelRig(t, "card", changes...)
			cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program"}, Directory: t.TempDir()}
			return openedWith(t, cfg).Disks
		}
		t.Run("one that shows only empty bays has none, and one that shows a drive has that alone", func(t *testing.T) {
			if got := installed(t, "disk", machines.Drive{Serial: "GONE", Absent: true}); len(got) != 0 {
				t.Errorf("disks %q", got)
			}
			if got := installed(t, "disk", serials("A-1")...); !slices.Equal(got, []string{"A-1"}) {
				t.Errorf("disks %q", got)
			}
		})
		t.Run("a system that is installed on another part than a disk brings none", func(t *testing.T) {
			if got := installed(t, "card"); len(got) != 0 {
				t.Errorf("disks %q", got)
			}
		})
		t.Run("a model with more drives than the VM holds is given one more than it holds, which it refuses", func(t *testing.T) {
			var many []string
			for i := range vm.MaxDisks + 5 {
				many = append(many, "D-"+strings.Repeat("x", i))
			}
			if got := openedWith(t, storedRig(t, serials(many...))).Disks; len(got) != vm.MaxDisks+1 {
				t.Errorf("%d disks", len(got))
			}
		})
	})
}

// taggable are the changes that have clients write the asset tag of the chassis at path, in the file, by the controller of set.
func taggable(file, path, set, settings string) []machines.Change {
	at := "  - path: " + path + "\n    style: bmc\n    allow: GET"
	return []machines.Change{machines.Replace(file, at+"\n", at+", PATCH\n"), machines.Replace(set, settings,
		"stored-settings: {resources: [/redfish/v1/Managers/1], pointers: [{pointer: /AssetTag, kind: string}]}")}
}

// The VM asks for the identity at each start of its program, and is given what the machine and its controllers hold then.
func TestHostIdentityNow(t *testing.T) {
	served := func(t *testing.T, cfg rig) (*replay, func() vm.Identity) {
		t.Helper()
		cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program", Memory: 512}, Directory: t.TempDir()}
		fs := hostsFaked(t)
		r := modelServed(t, cfg)
		return r, fs.opened()[0].cfg.Identity
	}
	tag := func(t *testing.T, r *replay, path, text string) {
		t.Helper()
		if got := r.Fetch(t, "PATCH", path, `{"AssetTag":`+text+`}`); got.Status/100 != 2 {
			t.Fatalf("the asset tag = %d %s", got.Status, got.Body)
		}
	}
	const chassis = "/redfish/v1/Chassis/1"
	linked := machines.Replace(countedFile, "      Name: System\n      Links: {", "      Name: System\n      Model: Box 1\n"+
		"      Links: {Chassis: [{\"@odata.id\": "+chassis+"}], ")
	t.Run("T-HOST-116", func(t *testing.T) {
		r, now := served(t, levelRig(t, "counted", append(taggable(countedFile, chassis, countedSet,
			"stored-settings: {resources: [/redfish/v1/Managers/1]}"), linked)...))
		want := vm.Identity{Product: "Box 1", ChassisSerial: "SYN-CHS-0001", ChassisAsset: "rack 7"}
		is := func(what string) {
			t.Helper()
			if got := now(); got != want {
				t.Errorf("%s: the identity is %+v, want %+v", what, got, want)
			}
		}
		is("at the start")
		tag(t, r, chassis, `"rack 9"`)
		want.ChassisAsset = "rack 9"
		is("a tag written")
		adminWant(t, r.n, 204, "POST", "/admin/v1/pins/set",
			`{"controller":"bmc","path":"`+chassis+`","pointer":"/AssetTag","value":"pinned"}`)
		is("a tag pinned in what Redfish shows")
		resetAs(t, r, "ForceOff")
		hostSettled(t, r)
		snap := snapshotOf(t, r.n)
		tag(t, r, chassis, `""`)
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"chassis","serial":"SYN-CHS-0002"}`)
		before := want
		want.ChassisAsset, want.ChassisSerial = "", "SYN-CHS-0002"
		is("a tag emptied and the chassis replaced")
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		want = before
		is("a snapshot restored")
	})
	t.Run("a chassis that another controller answers for has the tag that this one was given", func(t *testing.T) {
		const board = "/redfish/v1/Chassis/Board_0"
		const file = "machines/relay.yaml"
		r, now := served(t, levelRig(t, "relay",
			machines.Replace(file, "path: "+board+"\n    style: relay\n    allow: GET\n",
				"path: "+board+"\n    style: relay\n    allow: GET, PATCH\n"),
			machines.Replace(file, "    body: {Name: Board_0}\n",
				"    body: {Name: Board_0, Manufacturer: Boards, AssetTag: a}\n"),
			machines.Replace(file, `      Links: {ManagedBy: [{"@odata.id": /redfish/v1/Managers/1}]}`,
				`      Links: {Chassis: [{"@odata.id": `+board+`}]}`),
			machines.Replace("platforms/relay/controllers/satellite/L1.yaml",
				"{resources: [/redfish/v1/Systems/Board_0/Memory/Dimm_0]}", "{pointers: [{pointer: /AssetTag, kind: string}]}")))
		tag(t, r, board, `"b"`)
		if got := now(); got.ChassisManufacturer != "Boards" || got.ChassisAsset != "b" {
			t.Errorf("the identity is %+v", got)
		}
	})
	t.Run("a move to another bundle keeps the tag, and has the rest as that level shows it", func(t *testing.T) {
		body := "    body: {Name: Chassis, Model: LEVELS-BOARD}\n"
		at := "  - path: /redfish/v1/Chassis/Self\n"
		rest := "    style: bmc\n    allow: GET, PATCH\n    build: Chassis\n    version: v1_29_0\n"
		of := func(when, maker string) string {
			return at + "    when: [" + when + "]\n" + rest +
				"    body: {Name: Chassis, Manufacturer: " + maker + ", AssetTag: a}\n"
		}
		changes := []machines.Change{machines.Replace(levelsFile, at+strings.Replace(rest, ", PATCH", "", 1)+body,
			of(`"!l2"`, "First")+of("l2", "Second")),
			machines.Replace(levelsFile, "      Model: LEVELS-SYSTEM\n",
				"      Links: {Chassis: [{\"@odata.id\": /redfish/v1/Chassis/Self}]}\n")}
		for _, level := range []string{"L1", "L2"} {
			changes = append(changes, machines.Replace("platforms/levels/controllers/bmc/"+level+".yaml", "stated:\n",
				"  stored-settings: {pointers: [{pointer: /AssetTag, kind: string}]}\nstated:\n"))
		}
		r, now := served(t, levelRig(t, "levels", changes...))
		tag(t, r, "/redfish/v1/Chassis/Self", `"b"`)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		if got, want := now(), (vm.Identity{ChassisManufacturer: "Second", ChassisAsset: "b"}); got != want {
			t.Errorf("the identity is %+v, want %+v", got, want)
		}
	})
}

// bootOption is an option of the levels machine's boot: its reference and the other members of its resource.
type bootOption struct{ ref, members string }

// optedRig is the levels machine, its system listing boot options in that order and showing a boot order where one is given, and
// a host in a virtual machine.
func optedRig(t *testing.T, order string, options ...bootOption) rig {
	t.Helper()
	const at = admitted.LevelsSystem + "/BootOptions"
	var links []string
	var bodies strings.Builder
	for _, o := range options {
		links = append(links, at+"/"+o.ref)
		bodies.WriteString("  - path: " + at + "/" + o.ref + "\n    style: bmc\n    allow: GET\n    build: BootOption\n" +
			"    version: v1_0_5\n    body: {Name: Boot Option, BootOptionReference: " + o.ref + o.members + "}\n")
	}
	boot := "      Boot:\n        BootOptions: {\"@odata.id\": " + at + "}\n"
	if order != "" {
		boot += "        BootOrder: " + order + "\n"
	}
	cfg := levelRig(t, "levels",
		machines.Replace(levelsFile, "      Model: LEVELS-SYSTEM\n", "      Model: LEVELS-SYSTEM\n"+boot),
		machines.Replace(levelsFile, "  - path: /redfish/v1/UpdateService\n",
			"  - path: "+at+"\n    style: bmc\n    allow: GET\n"+
				"    collection: {type: BootOptionCollection, name: Boot Options, members: ["+strings.Join(links, ", ")+"]}\n"+
				bodies.String()+"  - path: /redfish/v1/UpdateService\n"))
	cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program", Memory: 512}, Directory: t.TempDir()}
	return cfg
}

// The boot options of the capture stand for the VM's devices by the kind that their path, or else their alias, gives.
func TestHostBootOptions(t *testing.T) {
	for _, c := range []struct {
		members string
		want    vm.Device
	}{
		{`, UefiDevicePath: "PciRoot(0x0)/Pci(0x1,0x0)/Pci(0x0,0x0)/NVMe(0x1,00-11-22-33-44-55-66-77)"`, vm.DeviceDisk},
		{`, UefiDevicePath: "PciRoot(0x0)/Pci(0x17,0x0)/Sata(0x0,0xFFFF,0x0)", Alias: Pxe`, vm.DeviceDisk},
		{`, UefiDevicePath: "PciRoot(0x0)/Pci(0x17,0x0)/Scsi(0x0,0x1)"`, vm.DeviceDisk},
		{`, UefiDevicePath: "PciRoot(0x0)/Pci(0x1,0x0)/MAC(02005E000001,0x1)/IPv4(0.0.0.0,0x0,DHCP)", DisplayName: a disk`,
			vm.DeviceNetwork},
		{`, UefiDevicePath: "PciRoot(0x0)/Pci(0x1,0x0)/MAC(02005E000001,0x1)/IPv4(0.0.0.0)/Uri()"`, vm.DeviceHTTP},
		{`, UefiDevicePath: "PciRoot(0x0)/Pci(0x1,0x0)/MAC(02005E000001,0x1)/IPv6(0000:0000:0000:0000)"`, ""},
		{`, UefiDevicePath: "HD(1,GPT,00112233-4455-6677-8899-AABBCCDDEEFF)/File(a)"`, ""},
		{`, UefiDevicePath: "PciRoot(0x0)/Pci(0x14,0x0)/USB(0x1,0x0)"`, vm.DeviceUSB},
		{`, UefiDevicePath: "PciRoot(0x0)/Pci(0x14,0x0)/USB(0x1,0x0)/CDROM(0x1,0x0,0x0)"`, vm.DeviceCD},
		{`, Alias: Hdd`, vm.DeviceDisk}, {`, Alias: Pxe`, vm.DeviceNetwork}, {`, Alias: UefiHttp`, vm.DeviceHTTP},
		{`, Alias: Usb`, vm.DeviceUSB}, {`, Alias: Cd`, vm.DeviceCD}, {`, Alias: UsbCd`, vm.DeviceCD},
		{`, Alias: Floppy`, ""}, {`, DisplayName: "UEFI PXEv4 NVMe(0x1)"`, ""},
	} {
		got := openedWith(t, optedRig(t, "[Boot0001, Boot0007]", bootOption{"Boot0001", c.members},
			bootOption{"Boot0007", ", Alias: Pxe"})).Options
		want := []vm.BootOption{{Reference: "Boot0001", Device: c.want}, {Reference: "Boot0007", Device: vm.DeviceNetwork}}
		if !slices.Equal(got, want) {
			t.Errorf("%s: the options are %+v, want %+v", c.members, got, want)
		}
	}
	t.Run("the order is the one that the system shows, and not that of the collection", func(t *testing.T) {
		cfg := openedWith(t, optedRig(t, "[Boot0007, \"\", Boot0003, Boot0001, Boot0007]", bootOption{"Boot0001", ", Alias: Hdd"},
			bootOption{"Boot0002", ", Alias: Pxe"}, bootOption{"Boot0007", ", Alias: Hdd"}))
		if want := []string{"Boot0007", "Boot0003", "Boot0001"}; !slices.Equal(cfg.Order, want) {
			t.Errorf("the order is %q, want %q", cfg.Order, want)
		}
		if len(cfg.Options) != 3 || cfg.Options[0].Reference != "Boot0001" {
			t.Errorf("the options are %+v", cfg.Options)
		}
	})
	t.Run("a system that shows no boot order has the VM given none, and so told of none", func(t *testing.T) {
		if got := openedWith(t, optedRig(t, "", bootOption{"Boot0001", ", Alias: Hdd"})); got.Options != nil || got.Order != nil {
			t.Errorf("the options are %+v in the order %q", got.Options, got.Order)
		}
	})
}

// What the last boot was asked for and could not be given is in the run's validity.
func TestHostBootUnmet(t *testing.T) {
	fs := hostsFaked(t)
	r := modelServed(t, hostCfg(t))
	listed := func() []operator.Divergence {
		var out []operator.Divergence
		for _, d := range r.n.Validity().Divergences {
			if d.Kind == operator.HostBoot {
				out = append(out, d)
			}
		}
		return out
	}
	if got := listed(); len(got) != 0 {
		t.Errorf("listed %+v", got)
	}
	fs.opened()[0].unmet = []string{vm.NoTarget, vm.StorePending}
	want := []operator.Divergence{{Kind: operator.HostBoot, Where: theComputer, What: vm.NoTarget},
		{Kind: operator.HostBoot, Where: theComputer, What: vm.StorePending}}
	if got := listed(); !slices.Equal(got, want) {
		t.Errorf("listed %+v, want %+v", got, want)
	}
}
