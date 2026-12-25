// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/tlscert"
)

// madePEM is a certificate made for the test, and its key, each as PEM.
func madePEM(t testing.TB, name string) (cert, key string) {
	t.Helper()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c, err := tlscert.SelfSigned(x509.Certificate{Subject: pkix.Name{CommonName: name}, NotBefore: at,
		NotAfter: at.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(c.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Certificate[0]})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// replaced is the action of a replace whose members are given as JSON, by pointer.
func replaced(members map[string]string) controller.ActionOutcome {
	var props []controller.Property
	for at, v := range members {
		props = append(props, controller.Property{Pointer: at, Value: json.RawMessage(v)})
	}
	return (&certified{path: "/c", replace: "/a"}).action("/a", props)
}

func TestCertificateReplaceAction(t *testing.T) {
	cert, key := madePEM(t, "a")
	_, other := madePEM(t, "b")
	str := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	replace := func(bundle string) map[string]string {
		return map[string]string{"/CertificateString": str(bundle), "/CertificateType": `"PEM"`,
			"/CertificateUri/@odata.id": `"/c"`}
	}
	t.Run("a certificate and its key are served, the certificate alone kept to be read back", func(t *testing.T) {
		got := replaced(replace(key + cert))
		if got.Verdict != controller.Passed || got.Serve == nil || string(got.Serve.PEM) != cert+key ||
			len(got.Keep) != 1 || got.Keep[0].Place != (controller.Place{Path: "/c", Pointer: "/CertificateString"}) ||
			string(got.Keep[0].Value) != str(cert) {
			t.Errorf("replace = %+v, want it served and the certificate kept", got)
		}
	})
	t.Run("another action is not the capability's", func(t *testing.T) {
		if got := (&certified{path: "/c", replace: "/a"}).action("/b", nil); got.Verdict != controller.Unjudged {
			t.Errorf("another action = %+v, want unjudged", got)
		}
	})
	t.Run("a replace not of the certificate and its key is refused naming what is wrong, never its value", func(t *testing.T) {
		with := func(at, v string) map[string]string {
			m := replace(cert + key)
			if v == "" {
				delete(m, at)
			} else {
				m[at] = v
			}
			return m
		}
		for _, c := range []struct {
			members  map[string]string
			verdict  controller.Verdict
			property string
		}{
			{replace(cert), controller.FormatError, "CertificateString"},
			{replace(key), controller.FormatError, "CertificateString"},
			{replace(other + cert), controller.FormatError, "CertificateString"},
			{with("/CertificateString", "7"), controller.TypeError, "CertificateString"},
			{with("/CertificateString", "null"), controller.TypeError, "CertificateString"},
			{with("/CertificateType", `"PKCS7"`), controller.NotInList, "CertificateType"},
			{with("/CertificateType", ""), controller.NotInList, "CertificateType"},
			{with("/CertificateUri/@odata.id", `"/other"`), controller.NotInList, "CertificateUri"},
			{with("/CertificateUri/@odata.id", ""), controller.NotInList, "CertificateUri"},
			{with("/Key", `"x"`), controller.Malformed, ""},
		} {
			got := replaced(c.members)
			if got.Verdict != c.verdict || got.Property != c.property || got.Serve != nil || got.Keep != nil ||
				got.Secret != (c.property != "") {
				t.Errorf("replace %v = %+v, want %v naming %q", c.members, got, c.verdict, c.property)
			}
		}
	})
}

// A replace is built over a captured certificate the service advertises its replace action for, at the target it
// advertises; a capture that holds no certificate, no service or no target builds none.
func TestBuildCertified(t *testing.T) {
	whole := files{"/c": `{"CertificateString":"x"}`, "/redfish/v1": `{"CertificateService":{"@odata.id":"/cs"}}`,
		"/cs": `{"Actions":{"#CertificateService.ReplaceCertificate":{"target":"/cs/replace"}}}`}
	caps := platform.Capabilities{CertificateReplace: &platform.CertificateReplace{Certificate: "/c"}}
	without := func(path, body string) files {
		f := maps.Clone(whole)
		f[path] = body
		return f
	}
	s := &Set{}
	if err := buildCertified(s, &building{ctx: Context{Source: whole}}, caps); err != nil || len(s.parts) != 1 ||
		*s.parts[0].(*certified) != (certified{path: "/c", replace: "/cs/replace"}) ||
		s.certificate != (controller.Place{Path: "/c", Pointer: "/CertificateString"}) {
		t.Errorf("built %+v, %v; want the replace at the advertised target", s, err)
	}
	for name, src := range map[string]files{
		"no certificate string": without("/c", `{}`),
		"no service":            without("/redfish/v1", `{}`),
		"no target":             without("/cs", `{"Actions":{}}`),
	} {
		if err := buildCertified(&Set{}, &building{ctx: Context{Source: src}}, caps); !errors.Is(err, ErrConfig) {
			t.Errorf("%s: %v, want ErrConfig", name, err)
		}
	}
}
