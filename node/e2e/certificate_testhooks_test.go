// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/characterize/admission"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/tlscert"
)

const (
	servedCert  = "/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates/1"
	replaceCert = "/redfish/v1/CertificateService/Actions/CertificateService.ReplaceCertificate"
	postCodeAt  = "  - path: /redfish/v1/Systems/1/Oem/Synthetic/PostCode\n"
)

// pemOf is a certificate made for the test, as PEM: the certificate and, apart, its key.
func pemOf(t *testing.T, name string) (cert, key string) {
	t.Helper()
	// Valid by the wall clock too, for a client drops a session whose certificate has expired.
	c, err := tlscert.SelfSigned(x509.Certificate{Subject: pkix.Name{CommonName: name},
		NotBefore: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)})
	testkit.Must(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(c.PrivateKey)
	testkit.Must(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Certificate[0]})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// withServedCertificate gives the stage machine a certificate service that replaces certificates and the certificate its
// service presents, captured holding captured, and switches certificate replacement on for it.
func withServedCertificate(t *testing.T, captured string) []machines.Change {
	t.Helper()
	quoted, err := json.Marshal(captured)
	testkit.Must(t, err)
	return []machines.Change{
		machines.Replace("machines/stage.yaml", postCodeAt, `  - path: /redfish/v1/CertificateService
    style: bmc
    allow: GET
    build: CertificateService
    version: v1_0_6
    body:
      Name: Certificate Service
      CertificateLocations: {"@odata.id": /redfish/v1/CertificateService/CertificateLocations}
      Actions:
        "#CertificateService.ReplaceCertificate": {target: `+replaceCert+`}
  - path: /redfish/v1/CertificateService/CertificateLocations
    style: bmc
    allow: GET
    build: CertificateLocations
    version: v1_0_4
    body: {Name: Certificate Locations, Links: {Certificates: [{"@odata.id": `+servedCert+`}]}}
  - path: `+servedCert+`
    style: bmc
    allow: GET
    build: Certificate
    version: v1_11_0
    body: {Name: HTTPS Certificate, CertificateType: PEM, CertificateString: `+string(quoted)+`}
  - path: /redfish/v1/Systems/1/Oem/Synthetic/PostCode
`),
		machines.Replace("machines/stage.yaml", "      Systems: {\"@odata.id\": /redfish/v1/Systems}\n",
			"      Systems: {\"@odata.id\": /redfish/v1/Systems}\n"+
				"      CertificateService: {\"@odata.id\": /redfish/v1/CertificateService}\n"),
		machines.Replace("platforms/stage/controllers/bmc/L1.yaml", "  staged-settings:",
			"  certificate-replace: {certificate: "+servedCert+"}\n  staged-settings:"),
	}
}

// presented is the certificate a new connection to the node's Redfish service is presented, in DER.
func presented(t *testing.T, r *replay) []byte {
	t.Helper()
	c := dialed(t, r)
	defer c.Close()
	return c.ConnectionState().PeerCertificates[0].Raw
}

// dialed is a connection to the node's Redfish service, its handshake done.
func dialed(t *testing.T, r *replay) *tls.Conn {
	t.Helper()
	conf := &tls.Config{InsecureSkipVerify: true} //nolint:gosec // the test reads what is presented
	c, err := tls.Dial("tcp", r.n.RedfishAddr().String(), conf)
	testkit.Must(t, err)
	return c
}

// stillAnswers says whether a connection still answers a read of the service root.
func stillAnswers(t *testing.T, c *tls.Conn) bool {
	t.Helper()
	if _, err := c.Write([]byte("GET /redfish/v1 HTTP/1.1\r\nHost: node\r\n\r\n")); err != nil {
		return false
	}
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode == 200
}

// jsonOf is v as JSON.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	testkit.Must(t, err)
	return string(b)
}

// resuming is a connection at TLS version v to the node's Redfish service that resumes a session from cache where it
// can, its handshake done and a read answered so the session's ticket is in hand.
func resuming(t *testing.T, r *replay, cache tls.ClientSessionCache, v uint16) *tls.Conn {
	t.Helper()
	conf := &tls.Config{InsecureSkipVerify: true, ClientSessionCache: cache, MinVersion: v, //nolint:gosec // reads it
		MaxVersion: v}
	c, err := tls.Dial("tcp", r.n.RedfishAddr().String(), conf)
	testkit.Must(t, err)
	if !stillAnswers(t, c) {
		t.Fatal("a resuming connection did not answer")
	}
	return c
}

// leaks names what of key, a PEM private key, body shows: its armour or a run of its base64.
func leaks(body, key string) string {
	if strings.Contains(body, "PRIVATE KEY") || strings.Contains(body, "-----BEGIN") {
		return "PEM armour"
	}
	var b64 string
	for _, l := range strings.Split(key, "\n") {
		if !strings.HasPrefix(l, "-----") {
			b64 += l
		}
	}
	for i := 0; i+12 <= len(b64); i++ {
		if strings.Contains(body, b64[i:i+12]) {
			return "the key's base64"
		}
	}
	return ""
}

// replacing asks the node to replace the certificate it presents with body's, and gives the status and body.
func replacing(t *testing.T, r *replay, certificate string) (int, string) {
	t.Helper()
	return replacingAt(t, r, certificate, servedCert)
}

// replacingAt is replacing, naming the certificate at uri.
func replacingAt(t *testing.T, r *replay, certificate, uri string) (int, string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"CertificateString": certificate, "CertificateType": "PEM",
		"CertificateUri": map[string]string{"@odata.id": uri}})
	testkit.Must(t, err)
	got := r.Fetch(t, "POST", replaceCert, string(body))
	return got.Status, string(got.Body)
}

// readBack is the certificate the served certificate resource holds.
func readBack(t *testing.T, r *replay) string {
	t.Helper()
	var s string
	testkit.Must(t, json.Unmarshal([]byte(pointed(t, r.Fetch(t, "GET", servedCert).Body, "/CertificateString")), &s))
	return s
}

// patchable lets a client PATCH the certificate the service presents, as some captures allow.
var patchable = machines.Replace("machines/stage.yaml", "    allow: GET\n    build: Certificate\n",
	"    allow: GET, PATCH\n    build: Certificate\n")

func TestCertificateReplace(t *testing.T) {
	t.Parallel()
	t.Run("a refusal of a write to the certificate shows none of a key written", func(t *testing.T) {
		captured, _ := pemOf(t, "captured")
		r := modelServed(t, levelRig(t, "stage", append(withServedCertificate(t, captured), patchable)...))
		_, key := pemOf(t, "written")
		long := key + strings.Repeat("=", 5000)
		for _, body := range []string{
			`{"CertificateString":` + jsonOf(t, key) + `}`,
			`{"CertificateString":` + jsonOf(t, long) + `}`,
			`{"CertificateString":[` + jsonOf(t, key) + `]}`,
			`{"CertificateString":{"k":` + jsonOf(t, key) + `}}`,
			`{"CertificateType":` + jsonOf(t, long) + `}`,
			`{"CertificateType":[` + jsonOf(t, key) + `]}`,
			`{"PrivateKey":` + jsonOf(t, long) + `}`,
			`{"PrivateKey":` + jsonOf(t, key) + `}`,
			`{"CertificateType":"PEM","CertificateString":` + jsonOf(t, long) + `}`,
			`{"Name":` + jsonOf(t, key) + `}`,
			`{"Id":` + jsonOf(t, key) + `}`,
			`{"@odata.id":` + jsonOf(t, key) + `}`,
			`{"Name":"HTTPS Certificate","CertificateString":` + jsonOf(t, key) + `}`,
		} {
			got := r.Fetch(t, "PATCH", servedCert, body)
			if leak := leaks(string(got.Body), key); got.Status/100 == 2 || leak != "" {
				t.Errorf("a PATCH of %.40s... = %d, showing %q; want refused, showing none of it", body, got.Status, leak)
			}
		}
	})
	t.Run("a replacement refuses a move to a level that does not replace the certificate, until a factory default",
		func(t *testing.T) {
			captured, _ := pemOf(t, "captured")
			cfg := levelRig(t, "stage", withServedCertificate(t, captured)...)
			// The level b2 is the same capture under a set that does not replace the certificate.
			to := admitted.To(machines.Crafted(t, withServedCertificate(t, captured)[:2]...),
				admission.Request{Platform: "stage"})
			was := cfg.Level
			cfg.Level = func(bundle string) (*admission.Resolved, error) {
				if bundle == "b2" {
					return to("b1")
				}
				return was(bundle)
			}
			r := modelServed(t, cfg)
			own := presented(t, r)
			cert, key := pemOf(t, "replacement")
			if code, body := replacing(t, r, cert+key); code/100 != 2 {
				t.Fatalf("a replace = %d %s, want it taken", code, body)
			}
			replaced := presented(t, r)
			code, body := adminSend(t, r.n, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if leak := leaks(body, key); code != 409 || leak != "" || readBack(t, r) != cert ||
				!bytes.Equal(presented(t, r), replaced) {
				t.Errorf("a move to a level that does not replace the certificate = %d, showing %q, leaving %q; want "+
					"409, showing none of the key, the replacement read back and presented", code, leak, readBack(t, r))
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/factory-default", `{"controller":"bmc"}`)
			hourOn(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if got := readBack(t, r); got != captured || !bytes.Equal(presented(t, r), own) {
				t.Errorf("at the new level the certificate read back is %q; want the captured one, the node's own presented",
					got)
			}
		})
	t.Run("T-SETTING-002", func(t *testing.T) {
		captured, _ := pemOf(t, "captured")
		r := modelServed(t, levelRig(t, "stage", withServedCertificate(t, captured)...))
		uncertified := modelServed(t, levelRig(t, "stage", withServedCertificate(t, captured)[:2]...))
		own := presented(t, r)
		kept := dialed(t, r)
		defer kept.Close()
		versions := []uint16{tls.VersionTLS12, tls.VersionTLS13}
		caches := map[uint16]tls.ClientSessionCache{}
		for _, v := range versions {
			caches[v] = tls.NewLRUClientSessionCache(4)
			resuming(t, r, caches[v], v).Close()
			resumed := resuming(t, r, caches[v], v)
			if !resumed.ConnectionState().DidResume {
				t.Errorf("at %s a session with the certificate unchanged was not resumed", tls.VersionName(v))
			}
			resumed.Close()
		}
		cert, key := pemOf(t, "replacement")
		block, _ := pem.Decode([]byte(cert))
		_, other := pemOf(t, "other")
		for _, c := range []struct{ what, body string }{
			{"no certificate", key},
			{"a key that does not match", cert + other},
			{"a key first that does not match", other + cert},
			{"a certificate with no key", cert},
			{"no PEM", "certificate"},
		} {
			code, body := replacing(t, r, c.body)
			if code != 400 || messageID([]byte(body)) != "PropertyValueFormatError" ||
				!strings.Contains(body, "CertificateString") {
				t.Errorf("a replace with %s = %d %s, want the family's 400 PropertyValueFormatError naming "+
					"CertificateString", c.what, code, body)
			}
			if leak := leaks(body, other+key); leak != "" {
				t.Errorf("the refusal of a replace with %s shows %s", c.what, leak)
			}
		}
		if code, body := replacingAt(t, r, cert+key, servedCert+"0"); code != 400 ||
			messageID([]byte(body)) != "PropertyValueNotInList" || !strings.Contains(body, "CertificateUri") {
			t.Errorf("a replace of a certificate the service does not present = %d %s, want the family's 400 "+
				"PropertyValueNotInList naming CertificateUri", code, body)
		}
		patched := r.Fetch(t, "PATCH", servedCert, `{"CertificateString":`+jsonOf(t, other)+`}`)
		if leak := leaks(string(patched.Body), other); patched.Status/100 == 2 || leak != "" {
			t.Errorf("a PATCH of the certificate with a key = %d, showing %q; want refused, showing none of it",
				patched.Status, leak)
		}
		if got := readBack(t, r); got != captured || !bytes.Equal(presented(t, r), own) {
			t.Fatalf("refused replaces changed the certificate: read back %q", got)
		}
		if code, body := replacing(t, r, cert+key); code/100 != 2 {
			t.Fatalf("a replace with a certificate and its key = %d %s, want it taken", code, body)
		}
		if got := readBack(t, r); got != cert || !bytes.Equal(presented(t, r), block.Bytes) {
			t.Errorf("after the replace the certificate read back is %q, and a new connection is presented the "+
				"replacement: %v", got, bytes.Equal(presented(t, r), block.Bytes))
		}
		if !bytes.Equal(kept.ConnectionState().PeerCertificates[0].Raw, own) || !stillAnswers(t, kept) {
			t.Error("a connection kept from before the replace lost its own certificate, or stopped answering")
		}
		for _, v := range versions {
			again := resuming(t, r, caches[v], v)
			if again.ConnectionState().DidResume || !bytes.Equal(again.ConnectionState().PeerCertificates[0].Raw,
				block.Bytes) {
				t.Errorf("at %s a session from before the replace was resumed (%v), or the replacement not presented",
					tls.VersionName(v), again.ConnectionState().DidResume)
			}
			again.Close()
			resumed := resuming(t, r, caches[v], v)
			if !resumed.ConnectionState().DidResume {
				t.Errorf("at %s a session under the replacement was not resumed", tls.VersionName(v))
			}
			resumed.Close()
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
		hourOn(t, r)
		if got := readBack(t, r); got != cert || !bytes.Equal(presented(t, r), block.Bytes) {
			t.Errorf("after a reset the certificate read back is %q; want the replacement, presented", got)
		}
		snap := snapshotOf(t, r.n)
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/factory-default", `{"controller":"bmc"}`)
		hourOn(t, r)
		if got := readBack(t, r); got != captured || !bytes.Equal(presented(t, r), own) {
			t.Errorf("after a factory default the certificate read back is %q; want the captured one, and the node's "+
				"own presented", got)
		}
		if leak := leaks(snapshotOf(t, r.n), key); leak != "" {
			t.Errorf("a snapshot after a factory default holds %s", leak)
		}
		if code, body := adminSend(t, r.n, "POST", "/admin/v1/restore", snap); code != 204 {
			t.Fatalf("restore = %d %s", code, body)
		}
		if got := readBack(t, r); got != cert || !bytes.Equal(presented(t, r), block.Bytes) {
			t.Errorf("after a restore the certificate read back is %q; want the replacement, presented", got)
		}
		edited := func(change func(bmc map[string]any)) string {
			var held struct {
				Format      int                       `json:"format"`
				Machine     json.RawMessage           `json:"machine"`
				Controllers map[string]map[string]any `json:"controllers"`
			}
			testkit.Must(t, json.Unmarshal([]byte(snap), &held))
			change(held.Controllers["bmc"])
			return jsonOf(t, held)
		}
		otherCert, otherKey := pemOf(t, "other pair")
		unpaired := edited(func(bmc map[string]any) { bmc["served"] = cert + other })
		storeless := edited(func(bmc map[string]any) { delete(bmc, "store") })
		junk := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a certificate")}))
		junkChain := edited(func(bmc map[string]any) {
			bmc["served"] = cert + junk + key
			for _, k := range bmc["store"].([]any) {
				if k := k.(map[string]any); k["pointer"] == "/CertificateString" {
					k["value"] = cert + junk
				}
			}
		})
		for _, c := range []struct {
			what string
			to   *replay
			snap string
		}{
			{"a certificate whose key does not match", r, unpaired},
			{"a pair of another certificate than the one kept", r,
				edited(func(bmc map[string]any) { bmc["served"] = otherCert + otherKey })},
			{"a certificate kept with no pair", r, edited(func(bmc map[string]any) { delete(bmc, "served") })},
			{"a pair into a set that does not replace certificates", uncertified, storeless},
			{"a pair with no certificate kept", r, storeless},
			{"a pair whose chain holds a block no client reads", r, junkChain},
		} {
			if code, body := adminSend(t, c.to.n, "POST", "/admin/v1/restore", c.snap); code != 400 {
				t.Errorf("a restore of %s = %d %s, want 400", c.what, code, body)
			}
		}
		if leak := leaks(func() string { _, b := adminSend(t, r.n, "POST", "/admin/v1/restore", unpaired); return b }(),
			other); leak != "" {
			t.Errorf("the refusal of a restore shows %s", leak)
		}
	})
}
