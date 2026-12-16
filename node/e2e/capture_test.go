// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tyto "github.com/sineferro/tyto/internal/cli/command"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/testkit"
)

// captureOf runs tyto capture, as the binary parses it, on args with only the node's account in its environment, and
// returns its exit code and what it wrote to standard error.
func captureOf(t *testing.T, args ...string) (int, string) {
	t.Helper()
	return tytoRun(t, append([]string{"capture"}, args...), "TYTO_USER="+replayAccount.UserName,
		"TYTO_PASSWORD="+replayAccount.Password)
}

// tytoRun runs tyto on args in this process, as the binary parses and reports it, with the environment of the test
// less every TYTO_ variable, then extra; it returns its exit code and standard error.
func tytoRun(t *testing.T, args []string, extra ...string) (int, string) {
	t.Helper()
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TYTO_") })
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	var stderr bytes.Buffer
	return tyto.Run(t.Context(), args, append(env, extra...), null, io.Discard, &stderr), stderr.String()
}

// holdsIn says whether any file under dir holds s.
func holdsIn(t *testing.T, dir, s string) bool {
	t.Helper()
	found := false
	err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() || found {
			return err
		}
		data, err := os.ReadFile(p)
		found = bytes.Contains(data, []byte(s))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestCapturedNodeSanitizes(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-303", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
			cfg := planted(t, m, modelledCfg(t, m, m.Bundles(t)[0]),
				map[string]map[string]any{m.System(): {"/SerialNumber": plantedSystemSerial}})
			r := modelServed(t, cfg)
			if got := r.fetch(t, "GET", m.System()); got.Status != 200 || !bytes.Contains(got.Body, []byte(plantedSystemSerial)) {
				t.Fatalf("GET %s = %d %.200q, want the node to serve the planted serial", m.System(), got.Status, got.Body)
			}
			dir := filepath.Join(t.TempDir(), "roost")
			if code, stderr := tytoRun(t, []string{"roost", "init", dir}); code != 0 {
				t.Fatalf("roost init exited %d, want 0 (stderr %q)", code, stderr)
			}
			if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
				t.Fatalf("git init: %v: %s", err, out)
			}
			key := filepath.Join(t.TempDir(), "sanitize.key")
			testkit.Must(t, os.WriteFile(key, []byte("tyto-sanitize-test-key-32-bytes!"), 0o600))
			settings := filepath.Join(t.TempDir(), "settings.yaml")
			testkit.Must(t, os.WriteFile(settings, []byte("interval: 0s\npass2-delay: 0s\n"), 0o600))
			if code, stderr := captureOf(t, "--target", "https://"+r.n.RedfishAddr().String(), "--insecure", "--label", "node",
				"--roost", dir, "--key", key, "--config", settings); code != 0 {
				t.Fatalf("the capture exited %d, want 0 (stderr %q)", code, stderr)
			}
			raws, err := os.ReadDir(filepath.Join(dir, "captures", "raw"))
			if err != nil || len(raws) != 1 {
				t.Fatalf("captures/raw holds %v (%v), want the one raw output", raws, err)
			}
			raw := filepath.Join(dir, "captures", "raw", raws[0].Name())
			clean := filepath.Join(dir, "captures", "sanitized", raws[0].Name())
			if _, err := os.Stat(filepath.Join(raw, marker.Name)); err != nil || !holdsIn(t, raw, plantedSystemSerial) {
				t.Fatalf("the raw capture is not marked (%v) or lacks the serial the node served; it must hold it", err)
			}
			if _, err := os.Stat(filepath.Join(clean, marker.Name)); !os.IsNotExist(err) {
				t.Errorf("the sanitized capture is marked: %v", err)
			}
			d, err := capdir.Open(clean)
			if err != nil {
				t.Fatalf("the sanitized capture does not read back: %v", err)
			}
			defer d.Close()
			if len(d.Requests) == 0 || d.Capture.Exit != 0 {
				t.Errorf("the capture holds %d requests and exit %d, want some and 0", len(d.Requests), d.Capture.Exit)
			}
			var report struct{ Findings []json.RawMessage }
			data, err := os.ReadFile(clean + ".sanitize-report.json")
			if err != nil || json.Unmarshal(data, &report) != nil || report.Findings == nil || len(report.Findings) != 0 {
				t.Errorf("the sanitize report holds findings or does not read (%v), want none", err)
			}
			if holdsIn(t, clean, plantedSystemSerial) {
				t.Errorf("the sanitized capture holds the serial the node served")
			}
			if code, stderr := tytoRun(t, []string{"capture", "verify", "--in", clean, "--roost", dir}); code != 0 {
				t.Errorf("capture verify exited %d, want 0 (stderr %q)", code, stderr)
			}
		})
	})
}
