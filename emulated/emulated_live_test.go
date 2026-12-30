// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/qemu/devices/i2c"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/emulated/forward"
	"go.yaml.in/yaml/v3"
)

// The live tests run a real firmware image in a real emulator; they are skipped where the environment names neither.
const (
	liveQEMU  = "TYTO_TEST_QEMU_ARM"
	liveImage = "TYTO_TEST_BMC_IMAGE"
)

// liveSettings are the emulator and the image, or a skip that says which is missing.
func liveSettings(t *testing.T) (qemu, image string) {
	t.Helper()
	for _, name := range []string{liveQEMU, liveImage} {
		if os.Getenv(name) == "" {
			t.Skipf("%s is not set: it names the %s", name, map[string]string{
				liveQEMU: "ARM system emulator program", liveImage: "firmware image to run"}[name])
		}
	}
	return os.Getenv(liveQEMU), os.Getenv(liveImage)
}

// sdkRecipe is the recipe of the public SDK image that the live tests run.
func sdkRecipe(t *testing.T) *platform.Recipe {
	t.Helper()
	rec := sdkRecipeOf()
	if rec == nil {
		t.Fatal("the SDK recipe cannot be read, or holds for no level")
	}
	return rec
}

// liveSlack is how long a live test waits past the recipe's own bound for the controller's word.
const liveSlack = 5 * time.Minute

func TestLive(t *testing.T) {
	// The steps share the one boot of the first, which is why it is the parent's to close.
	parent := t
	var booted *Controller
	var loggedIn *shell
	shellOf := func(t *testing.T) *shell { // the one login of the steps, which a second would wait for in vain
		if loggedIn == nil {
			loggedIn = login(t, booted)
		}
		return loggedIn
	}
	var fromFirmware await.Output // what the firmware writes to the port that joins the host's console
	t.Run("T-EMUC-010", func(t *testing.T) {
		qemu, image := liveSettings(t)
		rec := sdkRecipe(t)
		words := make(chan Word, 16)
		var log await.Output
		dir := filepath.Join(t.TempDir(), "bmc")
		console := func() string { b, _ := os.ReadFile(filepath.Join(dir, "console.log")); return string(b) }
		c, err := Open(Config{QEMU: qemu, Directory: dir, Image: image, Recipe: rec,
			MACs: at(macOne), Clock: clock.Real(), Log: &log, Console: emutest.Record(parent, "bmc"),
			Tell: func(w Word) { words <- w }, Typed: func(b []byte) { _, _ = fromFirmware.Write(b) }})
		if err != nil {
			t.Fatalf("Open: %v\n%s", err, log.String())
		}
		parent.Cleanup(c.Close)
		if c.Unlisted() {
			t.Error("the SDK image is not among the recipe's")
		}
		c.Start()
		select {
		case w := <-words:
			if w.Kind != Ready {
				t.Fatalf("told %+v\nconsole:\n%s\nlog:\n%s", w, console(), log.String())
			}
		case <-time.After(rec.Ready.Within + liveSlack):
			t.Fatalf("no word told\nlog:\n%s", log.String())
		}
		direct := &http.Client{Timeout: time.Minute, Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", c.Addr().String())
			},
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the firmware's own certificate
		client := &http.Client{Timeout: time.Minute, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the firmware's own certificate
		resp, err := direct.Get("https://127.0.0.1/redfish/v1/")
		if err != nil {
			t.Fatalf("the service root: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("the service root answered %d", resp.StatusCode)
		}
		// The same read through the splice a node puts before the firmware.
		front, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(func() { cancel(); front.Close() })
		go func() {
			for {
				conn, err := front.Accept()
				if err != nil {
					return
				}
				go forward.Splice(ctx, clock.Real(), conn, func(ctx context.Context) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", c.Addr().String())
				}, time.Minute)
			}
		}()
		through, err := client.Get("https://" + front.Addr().String() + "/redfish/v1/")
		if err != nil {
			t.Fatalf("the service root through the splice: %v", err)
		}
		through.Body.Close()
		if through.StatusCode != http.StatusOK {
			t.Errorf("the service root through the splice answered %d", through.StatusCode)
		}
		booted = c
	})
	t.Run("T-EMUC-053", func(t *testing.T) {
		if booted == nil {
			t.Skip("no firmware was booted for it")
		}
		// The firmware's own console is where its side is read and written, and the controller's Console and Typed are the
		// host's: no machine is between them, which the node's own tests cover.
		sh := shellOf(t)
		// The firmware's console server owns the port and keeps what arrives on it in its log, which is where the firmware's
		// side of the host's text is read.
		for _, text := range []string{"one\n", "two \n", "three\n"} {
			booted.Console([]byte(text))
		}
		const read = "tr -d '\\r' < /var/log/obmc-console.log"
		waited := time.Now().Add(time.Minute)
		for !strings.Contains(sh.run(t, read), "one\ntwo \nthree") && time.Now().Before(waited) {
			time.Sleep(time.Second)
		}
		if got := sh.run(t, read); !strings.Contains(got, "one\ntwo \nthree") {
			t.Errorf("the firmware kept %q of the host's text", got)
		}
		sh.run(t, "printf 'login: \\nroot\\n' > /dev/ttyS2")
		waited = time.Now().Add(time.Minute)
		for !strings.Contains(fromFirmware.String(), "login: \nroot\n") && time.Now().Before(waited) {
			time.Sleep(100 * time.Millisecond)
		}
		if got := fromFirmware.String(); got != "login: \nroot\n" {
			t.Errorf("the host got %q from the firmware", got)
		}
	})
	t.Run("T-EMUC-060", func(t *testing.T) {
		if booted == nil {
			t.Skip("no firmware was booted for it")
		}
		sensor, ok := booted.Parts()[0].Device.(*i2c.Sensor)
		if !ok {
			t.Fatalf("the SDK recipe's first part is %T, not a sensor", booted.Parts()[0].Device)
		}
		sensor.Set(21.5)
		sensor.SetSilent(false) // before the driver looks for the part, which a part that is not there does not answer
		sh := shellOf(t)
		sh.run(t, "echo lm75 0x4a > /sys/bus/i2c/devices/i2c-4/new_device; sleep 1")
		const reading = "cat /sys/bus/i2c/devices/4-004a/hwmon/hwmon*/temp1_input"
		for _, c := range []struct {
			celsius float64
			want    string
		}{{21.5, "21500"}, {30.5, "30500"}, {-12.5, "-12500"}} {
			sensor.Set(c.celsius)
			if got := sh.run(t, reading); got != c.want {
				t.Errorf("the firmware read %q of %v C, want %q", got, c.celsius, c.want)
			}
		}
		sensor.SetSilent(true)
		if got := sh.run(t, reading+" 2>&1; echo rc $?"); strings.HasSuffix(got, "rc 0") {
			t.Errorf("the firmware read %q of a part that does not answer", got)
		}
	})
}

// shell is the firmware's own serial console, typed at as a person at it does.
type shell struct {
	c     *Controller
	taken string // the end of the console's text that has been taken, which the ring may since have moved up
	n     int
}

func (s *shell) text() string {
	s.c.mu.Lock()
	r := s.c.cur
	s.c.mu.Unlock()
	return string(r.ring.text())
}

func (s *shell) typed(text string) {
	s.c.mu.Lock()
	r := s.c.cur
	s.c.mu.Unlock()
	_, _ = r.proc.Console.Write([]byte(text))
}

// until returns the console's text after what was last taken, once it matches re, and takes it. The console has no event to
// wait on in a release build, so it is looked at again every so often.
func (s *shell) until(t *testing.T, re *regexp.Regexp, bound time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(bound)
	for {
		text, from := s.text(), 0
		if i := strings.LastIndex(text, s.taken); s.taken != "" && i >= 0 {
			from = i + len(s.taken)
		}
		if loc := re.FindStringIndex(text[from:]); loc != nil {
			out := text[from : from+loc[1]]
			s.taken = text[max(0, from+loc[1]-256) : from+loc[1]]
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("the console never showed %v: %q", re, text[from:])
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// login logs in at the console, which the SDK image's documentation gives the account of, and returns it at a shell.
func login(t *testing.T, c *Controller) *shell {
	t.Helper()
	s := &shell{c: c}
	s.until(t, regexp.MustCompile(`login: `), liveSlack)
	s.typed("root\n")
	s.until(t, regexp.MustCompile(`assword: `), time.Minute)
	s.typed("0penBmc\n")
	s.until(t, regexp.MustCompile(`[#$] `), time.Minute)
	s.run(t, "stty cols 300 -echo")
	return s
}

// run has the shell do a command and returns what it wrote.
func (s *shell) run(t *testing.T, command string) string {
	t.Helper()
	s.n++
	s.typed(fmt.Sprintf("echo __\"B\"%[1]d; %[2]s; echo __\"E\"%[1]d\n", s.n, command))
	out := s.until(t, regexp.MustCompile(fmt.Sprintf(`__B%[1]d\r?\n(?s:.*?)__E%[1]d`, s.n)), time.Minute)
	out = ansi.ReplaceAllString(strings.ReplaceAll(out, "\r", ""), "")
	_, body, _ := strings.Cut(out, fmt.Sprintf("__B%d\n", s.n))
	body, _, _ = strings.Cut(body, fmt.Sprintf("__E%d", s.n))
	return strings.TrimSpace(body)
}

var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)

// sdkRecipeOf is sdkRecipe for a program that has no test to fail: nil where the recipe cannot be had.
func sdkRecipeOf() *platform.Recipe {
	b, err := os.ReadFile(filepath.Join("testdata", "sdk.yaml"))
	if err != nil {
		return nil
	}
	var e platform.Emulation
	if yaml.Unmarshal(b, &e) != nil {
		return nil
	}
	rec, _ := e.For("")
	return rec
}

func TestSDKRecipe(t *testing.T) {
	rec := sdkRecipe(t)
	for i, s := range rec.Storage {
		if s.Index == nil {
			t.Fatalf("storage %d has no index, which a loaded recipe carries", i)
		}
	}
	macs := map[string][6]byte{"eth0": macOne}
	_, err := commandLine(rec, played(t, rec), testkit.SocketDir(t), macs, "127.0.0.1:8443", "127.0.0.1:8623", true, nil, nil)
	if err != nil {
		t.Errorf("the SDK recipe makes no command line: %v", err)
	}
}
