// SPDX-License-Identifier: BSD-3-Clause

package clients_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/updraft/plantapi"
)

const (
	storyLogin  = "admin"
	storySecret = "change-this-one"
	storyNodes  = 4
	storyScale  = 60
	storyPDU    = "/redfish/v1/PowerEquipment/RackPDUs/1"
	// 32473 is the number that RFC 5612 keeps for examples; column 6 of this table is the command of an outlet.
	storyOutletCommand = ".1.3.6.1.4.1.32473.1.1.3.1.6."
)

// story is a tyto with four servers, and an updraft whose plant "gpu" has them in its rack, on two switched PDUs.
type story struct {
	t        *testing.T
	ctx      context.Context
	dir      string
	plant    *plantapi.Client
	admin    []string // the operator API of each node
	redfish  []string
	token    string // of the nodes
	pdus     map[string]storyThing
	http     map[string]*http.Client // by PDU, and "" for a node, whose certificate nobody else knows
	endPlant func()
}

type storyThing struct {
	Thing, Redfish, SNMP, Certificate, User, Password string
}

// The whole of it on the real programs: a tyto in a hall of updraft, on PDUs that management software switches. It needs the
// source of updraft, which TYTO_TEST_UPDRAFT names, and then net-snmp too.
func TestStoryWithUpdraft(t *testing.T) {
	source := os.Getenv("TYTO_TEST_UPDRAFT")
	if source == "" {
		t.Skip("TYTO_TEST_UPDRAFT does not name the source of updraft")
	}
	snmpset, err := exec.LookPath("snmpset")
	if err != nil {
		t.Fatalf("the story switches an outlet with snmpset of net-snmp: %v", err)
	}
	source, err = filepath.Abs(source)
	if err != nil {
		t.Fatal(err)
	}
	s := startStory(t, source)

	s.until("the rack is at rest", func() bool { return s.look().Plant.Racks["r1"] != nil })
	rest := s.look().Plant
	behind, aisle := rest.Racks["r1"].Behind, rest.Rooms["gpu-room"].Aisles["row/rear"].Temperature

	var inputs []string
	for _, gpu := range []string{"1", "2", "3", "4"} {
		inputs = append(inputs, `{"signal":"gpu`+gpu+`.load","value":"1"}`)
	}
	for _, node := range s.admin {
		s.want(204, node, "machine/inputs", `{"inputs":[`+strings.Join(inputs, ",")+`]}`)
	}
	s.until("load warms the outlet of the rack and then its aisle", func() bool {
		p := s.look().Plant
		return p.Racks["r1"].Behind > behind+5 && p.Rooms["gpu-room"].Aisles["row/rear"].Temperature > aisle+5
	})
	s.until("the fans of the loaded server have come up", func() bool { return s.sensor("Fan1") > 6000 })

	s.plantDoes("airHandler/off", "gpu-room/crah1")
	s.until("without its air handler the server's inlet warms and its fans follow", func() bool {
		return s.sensor("Inlet_Temp") > 26 && s.sensor("Fan1") > 6400
	})
	s.plantDoes("airHandler/on", "gpu-room/crah1")

	const inlet = `{"signal":"chassis.inlet","value":"20"}`
	if status, body := s.operator("POST", s.admin[0], "machine/input", inlet); status != 409 ||
		!strings.Contains(body, "linked") {
		t.Errorf("while a plant drives it the operator is answered %d %s", status, body)
	}
	if scale := s.scaleOfNode(); scale != storyScale {
		t.Errorf("the node goes at %v, the plant at %d", scale, storyScale)
	}

	a := s.pdus["r1-a"]
	set := exec.CommandContext(s.ctx, snmpset, "-v2c", "-c", "private", "-On", a.SNMP, storyOutletCommand+"1", "i", "2")
	set.Env = append(os.Environ(), "SNMP_PERSISTENT_DIR="+s.dir, "SNMPCONFPATH="+s.dir, "MIBS=")
	if out, err := set.CombinedOutput(); err != nil {
		t.Fatalf("snmpset: %v\n%s", err, out)
	}
	s.until("the server has lost one feed and runs on the other", func() bool {
		told := s.look().Told["r1/n1"]
		return told.Feeds[0] == 0 && told.Feeds[1] > 1000
	})
	if power := s.powerOfNode(); power != "on" {
		t.Fatalf("with one cord dark the host is %q", power)
	}

	s.outlet("r1-b", "Off")
	s.until("with both outlets off the server is dark and draws nothing", func() bool {
		p := s.look()
		told, n1 := p.Told["r1/n1"], p.Plant.Devices["r1/n1"]
		return told.Feeds[0] == 0 && told.Feeds[1] == 0 && !n1.Live && n1.Watts == 0 && s.powerOfNode() == "off"
	})
	if p := s.look().Plant; !p.Devices["r1/n2"].Live || p.Devices["r1/n2"].Watts == 0 {
		t.Errorf("the server beside it is %+v", p.Devices["r1/n2"])
	}

	s.outlet("r1-a", "On")
	s.outlet("r1-b", "On")
	s.until("with power back the host starts again, as its policy says", func() bool {
		told := s.look().Told["r1/n1"]
		return s.powerOfNode() == "on" && told.Feeds[0] > 0 && told.Feeds[1] > 0
	})

	s.plantScale(0)
	s.until("a plant that stands holds the clock of the node", func() bool { return s.scaleOfNode() == 0 })
	s.plantScale(storyScale / 2)
	s.until("the node goes by the plant's scale again", func() bool { return s.scaleOfNode() == storyScale/2 })

	s.endPlant()
	s.want(204, s.admin[0], "machine/input", inlet)
	s.want(200, s.admin[0], "clock/scale", `{"scale":1}`)
}

// startStory builds both programs and runs them as a reader of the guide does, on ports that the system picks.
func startStory(t *testing.T, source string) *story {
	t.Helper()
	// A failsafe that no passing run waits for. It outlives the test's context, so that the programs are stopped in order.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Minute)
	t.Cleanup(cancel)
	s := &story{t: t, ctx: ctx, dir: t.TempDir(), http: map[string]*http.Client{}, pdus: map[string]storyThing{}}
	tyto, updraft := filepath.Join(s.dir, "tyto"), filepath.Join(s.dir, "updraft")
	s.build("github.com/sineferro/tyto", tyto, "")
	s.build(".", updraft, source)

	roost := filepath.Join(source, "examples", "roost")
	s.file("accounts", storyLogin+":"+storySecret+":Administrator\n")
	s.file("pdu-snmp.yaml", "communities:\n  - {name: private, write: true}\n")
	s.file("manage.yaml", "ports: {redfish: 0, snmp: 0}\nsnmp: pdu-snmp.yaml\naccounts: accounts\nthings:\n"+
		"  r1-a: {address: 127.0.0.1}\n  r1-b: {address: 127.0.0.1}\n")

	lines, _ := s.start(tyto, "serve", "--roost", roost, "--platform", "gpu-server", "--count", strconv.Itoa(storyNodes),
		"--deployment-id", "lab", "--addr", "127.0.0.1:0", "--admin-addr", "127.0.0.1:0",
		"--admin-token-file", "lab.token", "--accounts", "accounts")
	for len(s.admin) < storyNodes {
		switch what, address, _ := strings.Cut(s.line(lines), " "); what {
		case "redfish":
			s.redfish = append(s.redfish, "https://"+address)
		case "admin":
			s.admin = append(s.admin, "http://"+address)
		}
	}
	s.token = s.read("lab.token")
	s.http[""] = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}

	args := []string{"serve", "--roost", roost, "gpu", "--listen", "127.0.0.1:0", "--token-file", "plant.token",
		"--link-token-file", "lab.token", "--manage", "manage.yaml", "--manage-inventory", "pdus.json"}
	for i, node := range s.admin {
		args = append(args, "--link", "r1/n"+strconv.Itoa(i+1)+"="+node)
	}
	lines, s.endPlant = s.start(updraft, args...)
	var said struct{ API string }
	s.decode([]byte(s.line(lines)), &said)
	token := s.read("plant.token")
	c, err := plantapi.Dial(said.API, func() string { return token }, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	s.plant = c
	s.plantScale(storyScale)

	var things []storyThing
	s.decode([]byte(s.read("pdus.json")), &things)
	for _, thing := range things {
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM([]byte(thing.Certificate))
		s.pdus[thing.Thing] = thing
		s.http[thing.Thing] = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	}
	s.until("every server is linked", func() bool {
		links := s.look().Links
		linked := 0
		for _, l := range links {
			if l.State == "linked" {
				linked++
			}
		}
		return linked == storyNodes
	})
	return s
}

func (s *story) build(pkg, to, dir string) {
	s.t.Helper()
	cmd := exec.CommandContext(s.ctx, "go", "build", "-o", to, pkg)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		s.t.Fatalf("go build %s: %v\n%s", pkg, err, out)
	}
}

func (s *story) file(name, text string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, name), []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *story) read(name string) string {
	s.t.Helper()
	text, err := os.ReadFile(filepath.Join(s.dir, name))
	if err != nil {
		s.t.Fatal(err)
	}
	return strings.TrimSpace(string(text))
}

// start runs a program in the story's directory, and gives the lines that it prints and what stops it, which every end of
// the test does too.
func (s *story) start(program string, args ...string) (<-chan string, func()) {
	s.t.Helper()
	cmd := exec.CommandContext(s.ctx, program, args...)
	cmd.Dir, cmd.WaitDelay = s.dir, 20*time.Second
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	var log bytes.Buffer
	cmd.Stderr = &log
	out, err := cmd.StdoutPipe()
	if err != nil {
		s.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	lines, drained := make(chan string, 4*storyNodes), make(chan struct{})
	go func() {
		defer close(drained)
		defer close(lines)
		for in := bufio.NewScanner(out); in.Scan(); {
			select {
			case lines <- in.Text():
			default:
			}
		}
	}()
	ended := false
	end := func() {
		if ended {
			return
		}
		ended = true
		_ = cmd.Process.Signal(syscall.SIGTERM)
		<-drained
		if err := cmd.Wait(); err != nil {
			s.t.Errorf("%s ended with %v\n%s", filepath.Base(program), err, log.String())
		} else if s.t.Failed() {
			s.t.Logf("%s:\n%s", filepath.Base(program), log.String())
		}
	}
	s.t.Cleanup(end)
	return lines, end
}

func (s *story) line(lines <-chan string) string {
	s.t.Helper()
	select {
	case line, open := <-lines:
		if open {
			return line
		}
		s.t.Fatal("the program ended before it said where it serves")
	case <-s.ctx.Done():
		s.t.Fatal("the program does not say where it serves")
	}
	return ""
}

// until asks until the APIs tell what is waited for.
func (s *story) until(what string, is func() bool) {
	s.t.Helper()
	for !is() {
		select {
		case <-s.ctx.Done():
			p, _ := s.plant.Plant(context.WithoutCancel(s.ctx))
			told, _ := json.Marshal([]any{p.Links, p.Told, p.Plant.Racks, p.Plant.Devices})
			s.t.Fatalf("it never came that %s: %s", what, told)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s *story) decode(text []byte, into any) {
	s.t.Helper()
	if err := json.Unmarshal(text, into); err != nil {
		s.t.Fatalf("%v: %s", err, text)
	}
}

func (s *story) look() plantapi.Plant {
	s.t.Helper()
	p, err := s.plant.Plant(s.ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	return p
}

func (s *story) plantDoes(act, of string) {
	s.t.Helper()
	if _, err := s.plant.Do(s.ctx, plantapi.Act{Do: act, Of: of}); err != nil {
		s.t.Fatal(err)
	}
}

func (s *story) plantScale(scale float64) {
	s.t.Helper()
	if _, err := s.plant.Scale(s.ctx, scale); err != nil {
		s.t.Fatal(err)
	}
}

// call sends a request to a node, whose client is "", or to a PDU. A BMC without power drops its connection, which is
// status 0.
func (s *story) call(client, method, url, body string, header ...string) (int, string) {
	s.t.Helper()
	req, err := http.NewRequestWithContext(s.ctx, method, url, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	if len(header) > 0 {
		req.Header.Set("Authorization", header[0])
	} else {
		req.SetBasicAuth(storyLogin, storySecret)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.http[client].Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	text, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return 0, err.Error()
	}
	return res.StatusCode, string(text)
}

func (s *story) operator(method, node, path, body string) (int, string) {
	s.t.Helper()
	return s.call("", method, node+"/admin/v1/"+path, body, "Bearer "+s.token)
}

func (s *story) want(status int, node, act, body string) {
	s.t.Helper()
	if got, text := s.operator("POST", node, act, body); got != status {
		s.t.Fatalf("%s is answered %d %s", act, got, text)
	}
}

// sensor is a reading of the first server as its BMC shows it by Redfish.
func (s *story) sensor(id string) float64 {
	s.t.Helper()
	status, text := s.call("", "GET", s.redfish[0]+"/redfish/v1/Chassis/1/Sensors/"+id, "")
	if status != 200 {
		s.t.Fatalf("the sensor %s is answered %d %s", id, status, text)
	}
	var sensor struct{ Reading float64 }
	s.decode([]byte(text), &sensor)
	return sensor.Reading
}

func (s *story) powerOfNode() string {
	s.t.Helper()
	status, text := s.operator("GET", s.admin[0], "machine/power", "")
	var computers []struct{ Computer, Power string }
	if status != 200 {
		s.t.Fatalf("the power is answered %d %s", status, text)
	}
	s.decode([]byte(text), &computers)
	return computers[0].Power
}

func (s *story) scaleOfNode() float64 {
	s.t.Helper()
	status, text := s.operator("GET", s.admin[0], "clock", "")
	var clock struct{ Scale float64 }
	if status != 200 {
		s.t.Fatalf("the clock is answered %d %s", status, text)
	}
	s.decode([]byte(text), &clock)
	return clock.Scale
}

// outlet switches outlet 1 of a PDU, which is a cord of the first server, by Redfish.
func (s *story) outlet(pdu, state string) {
	s.t.Helper()
	at := s.pdus[pdu].Redfish + storyPDU + "/Outlets/1/Actions/Outlet.PowerControl"
	if status, text := s.call(pdu, "POST", at, `{"PowerState":"`+state+`"}`); status != 204 {
		s.t.Fatalf("outlet 1 of %s is answered %d %s", pdu, status, text)
	}
}
