// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/bits"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/cpld"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/machine"
)

// liveCPLD is a newer image of the second board than liveCatalina names: the older one has no CPLD updater.
const liveCPLD = "TYTO_TEST_CATALINA_CPLD_IMAGE"

// jedecOf is a fuse file as the vendor's tools write it, of pages pages of fill and the usercode: a synthetic design.
func jedecOf(pages int, fill byte, usercode uint32) []byte {
	var b strings.Builder
	b.WriteString("\x02*\nNOTE DEVICE NAME:\tLCMXO3LF-4300C-5BG256*\n")
	fmt.Fprintf(&b, "QF%d*\nG0*\nF0*\nL000000\n", pages*128)
	sum := uint16(0)
	for range pages {
		for range 16 {
			fmt.Fprintf(&b, "%08b", fill)
			sum += uint16(bits.Reverse8(fill))
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "*\nNOTE END CONFIG DATA*\nC%04X*\nNOTE User Electronic Signature Data*\nUH%08X*\n\x03", sum, usercode)
	wire := uint16(0)
	for _, c := range []byte(b.String()) {
		wire += uint16(c)
	}
	fmt.Fprintf(&b, "%04X", wire)
	return []byte(b.String())
}

// fuseFileRead is a fuse file as the image's updater parses it: the configuration bytes it programs, the checksum it
// compares, the usercode it programs and the device named. Lines are taken by their leading tag, and a usercode only
// from the line after the electronic signature's note.
type fuseFileRead struct {
	cf       []byte
	checksum uint64
	usercode uint64
	device   string
}

func readFuseFile(t *testing.T, jed []byte) fuseFileRead {
	t.Helper()
	var r fuseFileRead
	var summed []byte
	state := ""
	for line := range strings.Lines(string(jed)) {
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			continue
		case strings.HasPrefix(line, "L000"), strings.HasPrefix(line, "NOTE EBR_INIT DATA"):
			state = "cf"
			continue
		case strings.HasPrefix(line, "NOTE END CONFIG DATA"):
			state = "end"
			continue
		case strings.HasPrefix(line, "NOTE USER MEMORY DATA"), strings.HasPrefix(line, "NOTE TAG DATA"):
			state = "ufm"
			continue
		case strings.HasPrefix(line, "NOTE User Electronic"):
			state = "usercode"
			continue
		case strings.HasPrefix(line, "C"):
			state = "checksum"
		case strings.HasPrefix(line, "NOTE DEVICE NAME"):
			r.device = line
		}
		hex := func(tag string) uint64 {
			v, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(line, tag), "*"), 16, 32)
			testkit.Must(t, err)
			state = ""
			return v
		}
		switch {
		case state == "cf" || state == "end" || state == "ufm":
			for line != "" && (line[0] == '0' || line[0] == '1') && len(line) >= 8 {
				v, err := strconv.ParseUint(line[:8], 2, 8)
				if err != nil {
					break
				}
				if state == "cf" {
					r.cf = append(r.cf, byte(v))
				} else {
					summed = append(summed, byte(v))
				}
				line = line[8:]
			}
		case state == "checksum":
			r.checksum = hex("C")
		case state == "usercode" && strings.HasPrefix(line, "UH"):
			r.usercode = hex("UH")
		}
	}
	sum := uint64(0)
	for _, b := range append(slices.Clone(r.cf), summed...) {
		sum += uint64(bits.Reverse8(b))
	}
	if sum&0xffff != r.checksum {
		t.Errorf("the updater sums %#x where the file says %#x", sum&0xffff, r.checksum)
	}
	return r
}

func TestCPLDFuseFile(t *testing.T) {
	t.Run("the updater reads the design's pages, its checksum and its usercode from the synthetic fuse file", func(t *testing.T) {
		for _, c := range []struct {
			pages    int
			fill     byte
			usercode uint32
		}{{8, 0x01, 0x0b}, {4000, 0x37, 0x0c}} {
			r := readFuseFile(t, jedecOf(c.pages, c.fill, c.usercode))
			if r.usercode != uint64(c.usercode) {
				t.Errorf("the updater programs usercode %#x, not %#x", r.usercode, c.usercode)
			}
			if len(r.cf) != c.pages*16 || slices.ContainsFunc(r.cf, func(b byte) bool { return b != c.fill }) {
				t.Errorf("the updater programs %d bytes, not %d of %#x", len(r.cf), c.pages*16, c.fill)
			}
			if !strings.Contains(r.device, "LCMXO3LF-4300C") {
				t.Errorf("the device named is %q", r.device)
			}
		}
	})
}

// updaterRecords has entity-manager give all that it exposes at once, as JSON. A program for each of its hundred objects takes
// the emulated processor half a minute, and more on a busy computer.
const updaterRecords = "busctl --json=short call xyz.openbmc_project.EntityManager /xyz/openbmc_project/inventory " +
	"org.freedesktop.DBus.ObjectManager GetManagedObjects"

// updater is what a package must name to reach a part's updater.
type updater struct {
	compatible string
	iana       uint32
}

// busNumber is the number that a property's value holds, as busctl gives it in JSON: a number, or a string of one.
func busNumber(value json.RawMessage) (uint64, bool) {
	text := string(value)
	if s, err := strconv.Unquote(text); err == nil {
		text = s
	}
	n, err := strconv.ParseUint(text, 0, 64)
	return n, err == nil
}

// updatersAt are the distinct records of updaterRecords' answer that are of the part at bus and address. The firmware
// information of a part is an interface beside that of its configuration, with the same name and one word more.
func updatersAt(answer []byte, bus, address uint64) []updater {
	var objects struct {
		Data []map[string]map[string]map[string]struct{ Data json.RawMessage }
	}
	if json.Unmarshal(answer, &objects) != nil {
		return nil
	}
	var out []updater
	for _, paths := range objects.Data {
		for _, interfaces := range paths {
			for name, info := range interfaces {
				part, is := strings.CutSuffix(name, ".FirmwareInfo")
				if !is {
					continue
				}
				b, okBus := busNumber(interfaces[part]["Bus"].Data)
				a, okAddress := busNumber(interfaces[part]["Address"].Data)
				iana, okIANA := busNumber(info["VendorIANA"].Data)
				var compatible string
				err := json.Unmarshal(info["CompatibleHardware"].Data, &compatible)
				if err != nil || !okBus || !okAddress || !okIANA ||
					b != bus || a != address || compatible == "" || len(compatible) > 255 || iana == 0 || iana > math.MaxUint32 {
					continue
				}
				if u := (updater{compatible, uint32(iana)}); !slices.Contains(out, u) {
					out = append(out, u)
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b updater) int {
		return cmp.Or(strings.Compare(a.compatible, b.compatible), cmp.Compare(a.iana, b.iana))
	})
	return out
}

// configured is the record that entity-manager exposes of the updater of the CPLD at bus 14, address 0x40, read at the BMC's
// shell: what a package must name. Records that differ fail the test, as which one applies is decided in the firmware.
func configured(t *testing.T, f *liveBMC) updater {
	t.Helper()
	kept := &keptShell{user: shellUser, password: shellPassword, dial: func(ctx context.Context) (net.Conn, error) {
		return f.emulatedOf().Dial(ctx, 22)
	}}
	defer kept.close()
	var records []updater
	read := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		out, err := kept.run(ctx, updaterRecords, nil)
		for _, u := range updatersAt(out, 14, 0x40) {
			if !slices.Contains(records, u) {
				records = append(records, u)
			}
		}
		return err == nil && len(records) > 0
	}
	f.await(t, "the record of the CPLD's updater", liveSettle*3, read)
	// A variant may be exposed after the first.
	if !read() {
		t.Fatal("the records could not be read again")
	}
	if len(records) != 1 {
		t.Fatalf("%d different records of the updater at bus 14, address 0x40, want 1", len(records))
	}
	return records[0]
}

// bootCounted boots image on the counted machine, its card the CPLD of the second level's file, beside a register file.
func bootCounted(t *testing.T, qemu, image string) *liveBMC {
	t.Helper()
	file, err := os.ReadFile(filepath.Join("testdata", "emulation", "catalina-cpld.yaml"))
	testkit.Must(t, err)
	recipe := regexp.MustCompile(`levels: \[[^\]]*\]\n    `).ReplaceAllString(string(file), "")
	recipe = strings.Replace(recipe, "of: gpu1, firmware: fw}", "of: card1, firmware: cfg}\n"+
		"      - {bus: aspeed.i2c.bus.14, address: 0x41, kind: cpld, of: card1,"+
		" registers: [{at: 0, reads: presence, of: card1}]}", 1)
	const hw, bundle = "platforms/counted/hardware.yaml", "platforms/counted/bundles/b1.yaml"
	cfg := levelRig(t, "counted",
		machines.Replace(hw, "card1: {kind: card}", "card1: {kind: card, firmware: [cfg]}"),
		machines.Replace(hw, "power: host}\n",
			"power: host, flash: [card1]}\nfirmwareRules:\n  card.cfg: {realisedBy: ac-cycle}\n"),
		machines.Replace(bundle, "controllers: {bmc: L1}", "controllers: {bmc: L1}\ncomponents: {card.cfg: \"0000000a\"}"),
		machines.Write(countedEmulation, recipe))
	cfg.Emulate = &EmulatedBMC{QEMU: qemu, Directory: filepath.Join(t.TempDir(), "emu"), Image: image, forwards: []int{22},
		record: emutest.Record(t, "bmc")}
	cfg.RedfishAddr, cfg.Log = testkit.Loopback(), &guardedBuffer{}
	n, err := cfg.New(t, clock.Real())
	testkit.Must(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	at := n.bmc.(*emulatedBMC).Emulator().Addr()
	f := &liveBMC{e: &emuNode{n: n}, base: "https://127.0.0.1",
		client: &http.Client{Timeout: time.Minute, Transport: &http.Transport{DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, at.Network(), at.String())
			},
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}} //nolint:gosec // the firmware's own certificate
	f.ready(t, "the firmware's service")
	return f
}

const inventory = "/redfish/v1/UpdateService/FirmwareInventory"

// listed is the entry of the firmware inventory at version, "" where there is none. The firmware writes a usercode's hex
// digits in capitals.
func (f *liveBMC) listed(version string) string {
	_, list := f.redfish("GET", inventory, "")
	members, _ := list["Members"].([]any)
	for _, m := range members {
		ref, _ := m.(map[string]any)
		path, _ := ref["@odata.id"].(string)
		if _, body := f.redfish("GET", path, ""); strings.EqualFold(fmt.Sprint(body["Version"]), version) {
			return path
		}
	}
	return ""
}

// pushed gives the package to the updater of target and returns the path of the task it starts.
func (f *liveBMC) pushed(t *testing.T, target string, pkg []byte) string {
	t.Helper()
	_, service := f.redfish("GET", "/redfish/v1/UpdateService", "")
	uri, _ := service["MultipartHttpPushUri"].(string)
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for _, p := range []struct {
		name, kind string
		data       []byte
	}{
		{"UpdateParameters", "application/json",
			[]byte(`{"Targets":["` + target + `"],"@Redfish.OperationApplyTime":"Immediate"}`)},
		{"UpdateFile", "application/octet-stream", pkg},
	} {
		h := textproto.MIMEHeader{"Content-Type": {p.kind},
			"Content-Disposition": {`form-data; name="` + p.name + `"; filename="` + p.name + `"`}}
		part, err := w.CreatePart(h)
		testkit.Must(t, err)
		_, err = part.Write(p.data)
		testkit.Must(t, err)
	}
	testkit.Must(t, w.Close())
	req, err := http.NewRequest("POST", f.base+uri, &body)
	testkit.Must(t, err)
	req.SetBasicAuth("root", "0penBmc")
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := f.client.Do(req)
	testkit.Must(t, err)
	defer resp.Body.Close()
	var task struct {
		ID string `json:"@odata.id"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 || json.Unmarshal(raw, &task) != nil || task.ID == "" {
		t.Fatalf("the firmware answered %d to the update, %d bytes and no task", resp.StatusCode, len(raw))
	}
	return task.ID
}

func (f *liveBMC) task(path string) string {
	_, body := f.redfish("GET", path, "")
	s, _ := body["TaskState"].(string)
	return s
}

func TestLiveCPLD(t *testing.T) {
	t.Run("T-EMUC-168", func(t *testing.T) {
		env := liveEnv(t, liveQEMU, liveCPLD)
		f := bootCounted(t, env[0], env[1])
		port, ok := f.emulatedOf().Parts()[0].Device.(*cpld.Port)
		if !ok {
			t.Fatal("the first part is no configuration port")
		}
		regs := f.emulatedOf().Parts()[1].Device
		var target string
		f.await(t, "the inventory to list the usercode", liveBoot, func() bool {
			target = f.listed("0000000a")
			return target != ""
		})
		u := configured(t, f)
		device := []pldmDescriptor{{ianaDescriptor, binary.LittleEndian.AppendUint32(nil, u.iana)},
			{vendorDescriptor, append(append([]byte{asciiString, byte(len(u.compatible))}, u.compatible...), 0)}}
		update := func(usercode uint32, pages int) string {
			version := fmt.Sprintf("%08x", usercode)
			fill := sha256.Sum256([]byte(version))[0]
			return f.pushed(t, target, pldmPackage(version, device, 1, version, jedecOf(pages, fill, usercode)))
		}
		cycle := func() {
			if r := f.e.n.act(machine.Reset{Target: "host", Class: machine.ACCycle}); r.Outcome != machine.Applied {
				t.Fatalf("the AC cycle = %+v", r)
			}
			f.ready(t, "the firmware after an AC cycle")
		}
		task := update(0x0b, 8)
		f.await(t, "the task to complete", liveBoot, func() bool { return f.task(task) == "Completed" })
		if f.listed("0000000b") == "" {
			t.Error("the inventory lists no package version")
		}
		cycle()
		f.await(t, "the machine's design to be the new one", liveSettle, func() bool { return design(f.e) == "0000000b" })
		if got := userCode(port); got != "0000000b" {
			t.Errorf("the part holds %q", got)
		}
		f.await(t, "the inventory to list the usercode", liveBoot, func() bool {
			target = f.listed("0000000b")
			return target != ""
		})
		// The first design is of 8 pages, so more than 10 written says that the erase is done and the pages are under way.
		among := port.Reached(10)
		task = update(0x0c, 4000)
		select {
		case <-among:
		case <-time.After(liveSettle):
			t.Fatal("the programmer never got among the pages")
		}
		select {
		case <-port.Reached(4000):
			t.Fatal("the cut came after the last page")
		default:
		}
		cycle()
		f.await(t, "the machine to hold no design", liveSettle, func() bool { return strings.HasSuffix(design(f.e), "!") })
		if portAnswers(regs) {
			t.Error("the register file of a CPLD with no design answers")
		}
		// The firmware may keep no task across its reboot; it must not say that the cut one completed.
		if f.task(task) == "Completed" || f.listed("0000000c") != "" {
			t.Error("the firmware reports the cut update as done")
		}
	})
}
