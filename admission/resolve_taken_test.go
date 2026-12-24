// SPDX-License-Identifier: BSD-3-Clause

package admission_test

import (
	"bytes"
	"compress/gzip"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/admitted"
	"github.com/sineferro/tyto/testing/machines"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// stubbed answers GET path with body, in gzip if zipped.
func stubbed(t *testing.T, path, body string, zipped bool) stubbmc.Rule {
	t.Helper()
	headers, data := []wire.Header{{Name: "Content-Type", Value: "application/json"}}, []byte(body)
	if zipped {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		if _, err := w.Write(data); err != nil || w.Close() != nil {
			t.Fatal(err)
		}
		headers, data = append(headers, wire.Header{Name: "Content-Encoding", Value: "gzip"}), b.Bytes()
	}
	headers = append(headers, wire.Header{Name: "Content-Length", Value: strconv.Itoa(len(data))})
	return stubbmc.Rule{Match: stubbmc.Match{Method: "GET", Path: path},
		Respond: stubbmc.Respond{Status: http.StatusOK, Reason: "OK", Headers: headers, Body: data}}
}

// A capture taken against a BMC, one of its answers in gzip, and sanitized into a roost's sanitized captures, is a start of
// that roost.
func TestCaptureIntoRoost(t *testing.T) {
	const user, password, coded = "operator", "stub-password", "/redfish/v1/Registries"
	dir := machines.Crafted(t)
	raw, key := filepath.Join(t.TempDir(), "raw"), filepath.Join(t.TempDir(), "key")
	out := filepath.Join(dir, "captures", "sanitized", "stubcap")
	if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, bytes.Repeat([]byte{0x5a}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("interval: 0s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := stubbmc.New(&stubbmc.Script{Tree: "../testing/testdata/dmtf/public-rackmount1",
		Auth:     &stubbmc.Auth{User: user, Password: password},
		Sessions: &stubbmc.Sessions{Location: stubbmc.LocationPath, Delete: stubbmc.DeleteOK},
		Rules: []stubbmc.Rule{stubbed(t, "/redfish/v1/", `{"@odata.id":"/redfish/v1/"}`, false),
			stubbed(t, coded, `{"@odata.id":"`+coded+`","Members":[]}`, true)},
	}, clock.Real())
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var stderr bytes.Buffer
	env := capture.Env{Stdin: &bytes.Buffer{}, Stdout: &bytes.Buffer{}, Stderr: &stderr, Getenv: func(k string) (string, bool) {
		v, ok := map[string]string{"TYTO_USER": user, "TYTO_PASSWORD": password}[k]
		return v, ok
	}}
	env.Program.Name, env.Program.Env = "tyto", "TYTO_"
	if err := capture.Main(t.Context(), env, map[string]string{"target": "https://" + b.Addr(), "insecure": "true", "raw": "true",
		"label": "plat", "out": raw, "no-probes": "true", "roost": dir, "family": "plain", "config": config}); err != nil {
		t.Fatalf("capture = %v (stderr %q)", err, stderr.String())
	}
	if err := sanitize.Main(sanitize.Env{Stdout: &bytes.Buffer{}, Stderr: &stderr},
		map[string]string{"in": raw, "out": out, "key": key}); err != nil {
		t.Fatalf("sanitize = %v (stderr %q)", err, stderr.String())
	}
	table, err := admitted.Families(dir)
	if err != nil {
		t.Fatal(err)
	}
	want, rep, err := importer.Import(out, importer.Options{Families: table})
	if err != nil {
		t.Fatalf("Import = %v", err)
	}
	if r, ok := want.Resource(coded); !ok || r.Coding != "gzip" {
		t.Errorf("the resource answered in gzip has coding %q (found %v)", r.Coding, ok)
	}
	res, err := admitted.Resolved(dir, admission.Request{Capture: &admission.Capture{Sanitized: "stubcap"}})
	if err != nil {
		t.Fatalf("Resolve = %v", err)
	}
	if got := res.Store(); len(want.Resources()) < 2 || !reflect.DeepEqual(got.Resources(), want.Resources()) ||
		got.Family() != "plain" ||
		!res.Taken().Equal(rep.Taken) {
		t.Errorf("%d resources of family %q, taken %v; the importer's %d, taken %v", len(got.Resources()), got.Family(),
			res.Taken(), len(want.Resources()), rep.Taken)
	}
	t.Run("the same capture under a name that is no id is refused unread", func(t *testing.T) {
		_, err := admitted.Resolved(dir, admission.Request{Capture: &admission.Capture{Sanitized: "stub:cap"}})
		var ref *admission.Refusal
		if !errors.As(err, &ref) || ref.Kind != admission.KindCapture {
			t.Errorf("Resolve = %v, want the capture refused", err)
		}
	})
}
