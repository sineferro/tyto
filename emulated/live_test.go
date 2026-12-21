// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/emulated/forward"
	"github.com/sineferro/tyto/platform"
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
	t.Run("T-EMUC-010", func(t *testing.T) {
		qemu, image := liveSettings(t)
		rec := sdkRecipe(t)
		words := make(chan Word, 16)
		var log lockedBuffer
		dir := filepath.Join(t.TempDir(), "bmc")
		console := func() string { b, _ := os.ReadFile(filepath.Join(dir, "console.log")); return string(b) }
		c, err := Open(Config{QEMU: qemu, Directory: dir, Image: image, Recipe: rec,
			MACs: map[string][6]byte{"eth0": macOne}, Addr: "127.0.0.1:0", Clock: clock.Real(), Log: &log,
			Tell: func(w Word) { words <- w }})
		if err != nil {
			t.Fatalf("Open: %v\n%s", err, log.String())
		}
		t.Cleanup(c.Close)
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
		client := &http.Client{Timeout: time.Minute, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the firmware's own certificate
		resp, err := client.Get("https://" + c.Addr().String() + "/redfish/v1/")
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
					return d.DialContext(ctx, "tcp", c.Addr().String())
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
	})
}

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
	if _, err := commandLine(rec, t.TempDir(), macs, "127.0.0.1:8443", "127.0.0.1:8623"); err != nil {
		t.Errorf("the SDK recipe makes no command line: %v", err)
	}
}
