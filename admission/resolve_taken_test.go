// SPDX-License-Identifier: BSD-3-Clause

package admission_test

import (
	"bytes"
	"compress/gzip"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/sineferro/roost/capture"
	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/sanitize"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/stubbmc"
	"github.com/sineferro/roost/wire"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/testing/admitted"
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
	table, err := admitted.Families(dir)
	if err != nil {
		t.Fatal(err)
	}
	made, err := capture.MakeDir(raw, "plat", clock.Real().Now())
	if err != nil {
		t.Fatal(err)
	}
	lim := capture.DefaultLimits()
	lim.Interval = 0
	run := &capture.Run{Target: &url.URL{Scheme: "https", Host: b.Addr()}, Auth: capture.Auth{User: user, Password: password},
		Limits: lim, Clock: clock.Real(), Out: made, Dial: (&net.Dialer{}).DialContext, Resolver: &net.Resolver{},
		Platform: "plat", Role: "bmc", Family: table.Rules["plain"].Seeds, FamilyName: "plain",
		Relay: table.Rules["plain"].RelayName(), Insecure: true}
	if sum, err := run.Do(t.Context()); err != nil || sum.Exit != 0 {
		t.Fatalf("the capture ended exit %d, stop %q: %v", sum.Exit, sum.Stop, err)
	}
	if err := sanitize.Run(t.Context(), raw, sanitize.Settings{Out: out, Key: key}); err != nil {
		t.Fatalf("sanitize = %v", err)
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
