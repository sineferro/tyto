// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"context"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/encoding/jsonwalk"
	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/tyto/machine/null"
)

const certsAt = "/redfish/v1/Systems/1/SecureBoot/SecureBootDatabases/db/Certificates"

// besides is a resource captured beside those of certsSim, or in place of one, with @at for the collection's path.
type besides struct {
	path string
	head []wire.Header
	body string
}

// certsSim is a controller whose collection holds one certificate as captured and has room for most.
func certsSim(t testing.TB, most int, more ...besides) *Sim {
	t.Helper()
	head := []wire.Header{{Name: "Content-Type", Value: "application/json"}, {Name: "Allow", Value: "GET, POST"},
		{Name: "ETag", Value: `"captured"`}}
	member := []wire.Header{{Name: "Content-Type", Value: "application/json"}, {Name: "Allow", Value: "GET, DELETE, PATCH"}}
	body := func(text string) []byte { return []byte(strings.ReplaceAll(text, "@at", certsAt)) }
	src := tree{certsAt: {Status: 200, Header: head,
		Body: body(`{"@odata.id":"@at","Members":[{"@odata.id":"@at/7"}],"Members@odata.count":1,
		"Members@odata.nextLink":"@at?$skip=1","Name":"C"}`)},
		certsAt + "/7":     {Status: 200, Header: member, Body: body(`{"@odata.id":"@at/7","CertificateString":"captured"}`)},
		certsAt + "/7/Oem": {Status: 200, Header: head, Body: body(`{"@odata.id":"@at/7/Oem"}`)}}
	for _, r := range more {
		src[r.path] = Resource{Status: 200, Header: r.head, Body: body(r.body)}
	}
	clk := clock.NewDriven(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))
	s, err := New(src, testErrs, null.New(clk), clk, WithWrites(Writes{Forms: writeForms(),
		Certificates: []CertificateCollection{{Path: certsAt, Most: most}}}), WithBootTime("bmc", 0))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func asks(s *Sim, method, path, body string) Answer {
	return s.Do(context.Background(), &Request{Method: method, Path: path, Body: []byte(body)})
}

// posting is the body of a POST of cert.
func posting(cert string) string {
	b, _ := json.Marshal(map[string]string{"CertificateString": cert, "CertificateType": "PEM"})
	return string(b)
}

// listed is the ids of the members that the collection lists.
func listed(t *testing.T, s *Sim) string {
	t.Helper()
	var c struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
		Count int `json:"Members@odata.count"`
	}
	a := asks(s, "GET", certsAt, "")
	if err := json.Unmarshal(a.Body, &c); err != nil || a.Status != 200 || c.Count != len(c.Members) {
		t.Fatalf("GET of the collection = %d %s", a.Status, a.Body)
	}
	var ids []string
	for _, m := range c.Members {
		ids = append(ids, strings.TrimPrefix(m.ID, certsAt+"/"))
	}
	return strings.Join(ids, " ")
}

func TestCertificateCollection(t *testing.T) {
	first, key := bundleOf(t, ecKey(t, elliptic.P256()))
	second, _ := bundleOf(t, ecKey(t, elliptic.P256()))
	took := func(t *testing.T, s *Sim, cert, id string) {
		t.Helper()
		a := asks(s, "POST", certsAt, posting(cert))
		at, _ := header(a.Header, "Location")
		var got struct{ CertificateString string }
		if err := json.Unmarshal(a.Body, &got); a.Status != 201 || at != certsAt+"/"+id || err != nil ||
			got.CertificateString != cert {
			t.Fatalf("POST = %d %q %s, want the certificate made as %s", a.Status, at, a.Body, id)
		}
		if read := asks(s, "GET", at, ""); read.Status != 200 || string(read.Body) != string(a.Body) {
			t.Errorf("GET %s = %d %s, want what the POST answered", at, read.Status, read.Body)
		}
	}
	t.Run("a certificate taken is listed after those captured, and shown with what it says of itself", func(t *testing.T) {
		s := certsSim(t, 3)
		took(t, s, first, "8")
		if a := asks(s, "POST", certsAt+"/", posting(second)); a.Status != 201 {
			t.Fatalf("a POST at the path with a slash = %d %s", a.Status, a.Body)
		}
		if a := asks(s, "GET", certsAt, ""); strings.Contains(string(a.Body), "nextLink") {
			t.Errorf("the collection with more in it reads %s, want all of it in one page", a.Body)
		}
		if tag, _ := header(asks(s, "GET", certsAt+"/8", "").Header, "ETag"); tag != "" {
			t.Errorf("the certificate has the tag %s, want not the collection's", tag)
		}
		if got := listed(t, s); got != "7 8 9" {
			t.Errorf("the collection lists %s, want 7 8 9", got)
		}
		var got struct {
			ID                                             string `json:"Id"`
			CertificateType, ValidNotBefore, ValidNotAfter string
			Issuer, Subject                                map[string]string
		}
		if err := json.Unmarshal(asks(s, "GET", certsAt+"/8", "").Body, &got); err != nil || got.ID != "8" ||
			got.CertificateType != "PEM" || got.ValidNotBefore != "2026-01-01T00:00:00Z" ||
			got.ValidNotAfter != "2026-01-01T01:00:00Z" || got.Issuer["CommonName"] != "c" || len(got.Subject) != 1 ||
			got.Subject["CommonName"] != "c" {
			t.Errorf("the certificate reads %+v, %v", got, err)
		}
	})
	t.Run("one deleted is gone, a captured one too, and its room is free", func(t *testing.T) {
		s := certsSim(t, 2)
		took(t, s, first, "8")
		if a := asks(s, "POST", certsAt, posting(second)); a.Status != 400 ||
			!strings.Contains(string(a.Body), "CreateLimitReachedForResource") {
			t.Errorf("a POST past the most = %d %s, want the limit's refusal", a.Status, a.Body)
		}
		for _, id := range []string{"7", "8"} {
			if a := asks(s, "DELETE", certsAt+"/"+id, ""); a.Status != 204 {
				t.Errorf("DELETE %s = %d %s", id, a.Status, a.Body)
			}
			for _, method := range []string{"GET", "DELETE"} {
				if a := asks(s, method, certsAt+"/"+id, ""); a.Status != 404 {
					t.Errorf("%s of %s once deleted = %d, want 404", method, id, a.Status)
				}
			}
		}
		if got := listed(t, s); got != "" {
			t.Errorf("the collection lists %s, want none", got)
		}
		took(t, s, second, "9")
		if a := asks(s, "GET", certsAt+"/8", ""); a.Status != 404 {
			t.Errorf("GET of the one deleted, with another added = %d, want 404", a.Status)
		}
	})
	t.Run("no id is given twice, over a factory default too, and none that the capture has", func(t *testing.T) {
		s := certsSim(t, 4, besides{certsAt + "/10", nil, `{"@odata.id":"@at/10"}`})
		took(t, s, first, "8")
		took(t, s, first, "9")
		asks(s, "DELETE", certsAt+"/9", "")
		asks(s, "DELETE", certsAt+"/8", "")
		s.id = "" // a machine that holds nothing takes no reset
		s.FactoryDefault()
		took(t, s, first, "11")
		for _, id := range []string{"11", "12", "13"} {
			asks(s, "DELETE", certsAt+"/"+id, "")
			n, _ := strconv.Atoi(id)
			took(t, s, second, strconv.Itoa(n+1))
		}
		if got := len(s.Save().Store); got != 2 {
			t.Errorf("the store holds %d values, want the certificate and the last id given", got)
		}
	})
	t.Run("the ids of one collection are not another's", func(t *testing.T) {
		const other = "/redfish/v1/Systems/1/SecureBoot/SecureBootDatabases/dbx/Certificates"
		s := certsSim(t, 3, besides{other, nil, `{"Members":[]}`})
		s.writeRules.Certificates = append(s.writeRules.Certificates, CertificateCollection{Path: other, Most: 2})
		took(t, s, first, "8")
		for _, id := range []string{"1", "2"} {
			a := asks(s, "POST", other, posting(first))
			if at, _ := header(a.Header, "Location"); at != other+"/"+id {
				t.Errorf("the other collection gave %s, want the id %s", at, id)
			}
			asks(s, "DELETE", certsAt+"/8", "")
			asks(s, "DELETE", other+"/"+id, "")
		}
		took(t, s, first, "9")
	})
	t.Run("what is captured below the collection and is no member of it is served as captured", func(t *testing.T) {
		s := certsSim(t, 2, besides{certsAt + "/Actions", nil, `{"@odata.id":"@at/Actions"}`})
		if a := asks(s, "GET", certsAt+"/Actions", ""); a.Status != 200 || !strings.Contains(string(a.Body), "Actions") {
			t.Errorf("GET = %d %s, want it as captured", a.Status, a.Body)
		}
		if a := asks(s, "DELETE", certsAt+"/Actions", ""); a.Status/100 == 2 {
			t.Errorf("DELETE = %d, want it refused", a.Status)
		}
		if got := listed(t, s); got != "7" {
			t.Errorf("the collection lists %s, want 7", got)
		}
	})
	t.Run("any other method is refused by what the path allows", func(t *testing.T) {
		s := certsSim(t, 2)
		took(t, s, first, "8")
		if allow, _ := header(asks(s, "GET", certsAt+"/8", "").Header, "Allow"); allow != "GET, DELETE" {
			t.Errorf("the certificate added allows %q, want GET, DELETE", allow)
		}
		for _, c := range []struct{ method, path, allow string }{{"DELETE", certsAt, "GET, POST"},
			{"POST", certsAt + "/7", "GET, DELETE, PATCH"}, {"PATCH", certsAt + "/8", "GET, DELETE"},
			{"POST", certsAt + "/8/", "GET, DELETE"}} {
			a := asks(s, c.method, c.path, "{}")
			if allow, n := header(a.Header, "Allow"); a.Status != 405 || allow != c.allow || n != 1 {
				t.Errorf("%s %s = %d %s, allowing %q, want 405 and %q", c.method, c.path, a.Status, a.Body, allow, c.allow)
			}
		}
		if a := asks(s, "GET", certsAt+"/7/Oem", ""); a.Status != 200 {
			t.Errorf("GET of what is captured below a certificate = %d, want it served", a.Status)
		}
		if a := asks(s, "DELETE", certsAt+"/7/x", ""); a.Status != 404 {
			t.Errorf("DELETE below a certificate = %d, want 404", a.Status)
		}
	})
	t.Run("a captured certificate is deleted unless its own Allow leaves that out", func(t *testing.T) {
		for _, c := range []struct {
			head   []wire.Header
			status int
			allow  string
			left   string
		}{{[]wire.Header{{Name: "Allow", Value: "GET, HEAD"}}, 405, "GET, HEAD", "7"}, {nil, 204, "", ""}} {
			s := certsSim(t, 2, besides{certsAt + "/7", c.head, `{"@odata.id":"@at/7"}`})
			a := asks(s, "DELETE", certsAt+"/7", "")
			if allow, _ := header(a.Header, "Allow"); a.Status != c.status || c.allow != "" && allow != c.allow {
				t.Errorf("captured with %v, DELETE = %d allowing %q, want %d and %q", c.head, a.Status, allow, c.status, c.allow)
			}
			if got := listed(t, s); got != c.left {
				t.Errorf("captured with %v, the collection then lists %q, want %q", c.head, got, c.left)
			}
			gone := Durable{Store: []StoredValue{{Place{certsAt + "/7", certificateString}, json.RawMessage("null")}}}
			if err := s.Restore(gone); (err == nil) != (c.left == "") {
				t.Errorf("captured with %v, a state that has it deleted = %v", c.head, err)
			}
		}
	})
	t.Run("one whose choice the machine does not take is refused and not held", func(t *testing.T) {
		s := certsSim(t, 2)
		s.writeRules.Certificates[0].Choice = "key"
		want := s.reply(s.writeRules.Forms.Machine.V, s.m.View().Now(), "")
		refused := func(method, path, body, left string) {
			t.Helper()
			a := asks(s, method, path, body)
			if a.Status != want.Status || string(a.Body) != string(want.Body) || listed(t, s) != left {
				t.Errorf("%s = %d %s, and the collection lists %q, want %d %s and %q", method, a.Status, a.Body, listed(t, s),
					want.Status, want.Body, left)
			}
		}
		refused("DELETE", certsAt+"/7", "", "7")
		s.keep([]StoredValue{{Place{certsAt + "/7", certificateString}, json.RawMessage("null")}})
		refused("POST", certsAt, posting(first), "")
	})
	t.Run("a refusal names what is wrong and quotes none of it", func(t *testing.T) {
		s := certsSim(t, 2)
		a := asks(s, "POST", certsAt, posting(first+key))
		if says := string(a.Body); a.Status != 413 || !strings.Contains(says, "CertificateString") ||
			strings.Contains(says, "BEGIN") {
			t.Errorf("a POST with a private key = %d %s", a.Status, a.Body)
		}
		if a := asks(s, "POST", certsAt, `{"CertificateType":"PEM"}`); a.Status != 400 ||
			!strings.Contains(string(a.Body), "PropertyMissing") {
			t.Errorf("a POST of no certificate = %d %s", a.Status, a.Body)
		}
		if got := listed(t, s); got != "7" || len(s.Save().Store) != 0 {
			t.Errorf("after the refusals the collection lists %s and the store holds %v", got, s.Save().Store)
		}
	})
}

// A snapshot keeps the certificates a client added and which captured ones it deleted, and a state that no client could have
// made is refused.
func TestCertificatesKept(t *testing.T) {
	cert, key := bundleOf(t, ecKey(t, elliptic.P256()))
	s := certsSim(t, 2)
	asks(s, "DELETE", certsAt+"/7", "")
	asks(s, "POST", certsAt, posting(cert))
	asks(s, "POST", certsAt, posting(cert))
	b, err := s.Save().Encode()
	if err != nil {
		t.Fatal(err)
	}
	to := certsSim(t, 2)
	asks(to, "POST", certsAt, posting(cert))
	d, err := ReadDurable(jsonwalk.New(b), to.Storable(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := to.Restore(d); err != nil || listed(t, to) != "8 9" || asks(to, "GET", certsAt+"/8", "").Status != 200 {
		t.Errorf("restored: %v, the collection lists %q, want 8 9", err, listed(t, to))
	}
	at := func(id, pointer, value string) StoredValue {
		return StoredValue{Place{certsAt + "/" + id, pointer}, json.RawMessage(value)}
	}
	text := string(quotedText(cert))
	spent8, spent9 := at("8", certificateString, `""`), at("9", certificateString, `""`)
	one, two, gone := at("1", certificateString, text), at("2", certificateString, text), at("7", certificateString, "null")
	for name, c := range map[string]struct {
		store []StoredValue
		ok    bool
	}{
		"one added":                         {[]StoredValue{one}, true},
		"the captured one gone":             {[]StoredValue{gone}, true},
		"another property":                  {[]StoredValue{at("1", "/Name", text)}, false},
		"one added in the captured's place": {[]StoredValue{at("7", certificateString, text)}, false},
		"one gone that was not captured":    {[]StoredValue{at("1", certificateString, "null")}, false},
		"a value of the collection":         {[]StoredValue{{Place{certsAt, "/Name"}, json.RawMessage(text)}}, false},
		"a certificate of the collection":   {[]StoredValue{{Place{certsAt, certificateString}, json.RawMessage(text)}}, false},
		"one not as it is kept":             {[]StoredValue{at("1", certificateString, string(quotedText(cert+"\n")))}, false},
		"no certificate":                    {[]StoredValue{at("1", certificateString, `"x"`)}, false},
		"a certificate and a key":           {[]StoredValue{at("1", certificateString, string(quotedText(cert+key)))}, false},
		"no string":                         {[]StoredValue{at("1", certificateString, "1")}, false},
		"an id that is no number":           {[]StoredValue{at("x", certificateString, text)}, false},
		"an id written otherwise":           {[]StoredValue{at("01", certificateString, text)}, false},
		"one twice":                         {[]StoredValue{gone, one, one}, false},
		"an id below 1":                     {[]StoredValue{at("0", certificateString, text)}, false},
		"a path with a slash after it":      {[]StoredValue{at("1/", certificateString, text)}, false},
		"the last id given":                 {[]StoredValue{one, spent9}, true},
		"two last ids given":                {[]StoredValue{spent8, spent9}, false},
		"the captured one's as the last id": {[]StoredValue{at("7", certificateString, `""`)}, false},
		"a last id that is no number":       {[]StoredValue{at("x", certificateString, `""`)}, false},
		"more than the most":                {[]StoredValue{one, two}, false},
		"as many as the most":               {[]StoredValue{one, two, gone}, true},
		"as many, and the last id given":    {[]StoredValue{one, two, gone, spent9}, true},
	} {
		err := certsSim(t, 2).Restore(Durable{Store: c.store})
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrDurable) {
			t.Errorf("%s: Restore = %v, want taken %v", name, err, c.ok)
		}
	}
}

// A controller that crashed keeps its certificates, which count whole: one that it cannot hold is not left out alone.
func TestCertificatesSalvaged(t *testing.T) {
	cert, _ := bundleOf(t, ecKey(t, elliptic.P256()))
	s, to := certsSim(t, 2), certsSim(t, 2)
	asks(s, "DELETE", certsAt+"/7", "")
	asks(s, "POST", certsAt, posting(cert))
	d := s.Save()
	if left, err := to.Salvage(d); err != nil || len(left) != 0 || listed(t, to) != "8" {
		t.Errorf("a salvage leaves out %v, %v, and the collection lists %q, want 8 alone", left, err, listed(t, to))
	}
	d.Store = append(d.Store, StoredValue{Place{certsAt + "/9", certificateString}, json.RawMessage(`"x"`)})
	if left, err := certsSim(t, 2).Salvage(d); !errors.Is(err, ErrDurable) {
		t.Errorf("a salvage with a certificate that is none leaves out %v, %v, want %v", left, err, ErrDurable)
	}
}

// A store of every place that it may hold is one that a snapshot reads back, and a level that holds none of the collections, or
// that captured a certificate at the last id given, takes a store without that id.
func TestCertificatesLastID(t *testing.T) {
	cert, _ := bundleOf(t, ecKey(t, elliptic.P256()))
	s := certsSim(t, 2)
	asks(s, "DELETE", certsAt+"/7", "")
	asks(s, "POST", certsAt, posting(cert))
	asks(s, "POST", certsAt, posting(cert))
	asks(s, "DELETE", certsAt+"/9", "")
	asks(s, "POST", certsAt, posting(cert))
	if n := len(s.Save().Store); n != 4 || n > s.Storable() {
		t.Errorf("the store holds %d values of the %d it may, want 4", n, s.Storable())
	}
	bare, listing := certsSim(t, 2), certsSim(t, 2, besides{certsAt, nil,
		`{"@odata.id":"@at","Members":[{"@odata.id":"@at/8"}],"Members@odata.count":1}`})
	bare.writeRules.Certificates = nil
	last := Durable{Store: []StoredValue{{Place{certsAt + "/8", certificateString}, json.RawMessage(`""`)}}}
	for name, c := range map[string]struct {
		to   *Sim
		left int
	}{"no collection": {bare, 0}, "a certificate there": {listing, 0}, "the same collection": {certsSim(t, 2), 1}} {
		fit := c.to.Fit(last)
		if err := c.to.Restore(fit); err != nil || len(fit.Store) != c.left {
			t.Errorf("a level with %s takes %v, %v, want %d values", name, fit.Store, err, c.left)
		}
	}
	if len(last.Store) != 1 {
		t.Error("the state it was fitted from has changed")
	}
}

// A stale surface lists the certificates it held as it went stale.
func TestCertificatesRemembered(t *testing.T) {
	cert, _ := bundleOf(t, ecKey(t, elliptic.P256()))
	s := certsSim(t, 2)
	held := copied(s, s.m.View())
	asks(s, "POST", certsAt, posting(cert))
	if _, there, _ := s.grownAt(certsAt+"/8", held); there {
		t.Error("the memory holds a certificate added after it")
	}
	if _, there, _ := s.grownAt(certsAt+"/8", Live(s.m.View())); !there {
		t.Error("the controller holds no certificate that it took")
	}
}

// certificateBodies are bodies of a POST of a certificate, each with what it is read as.
func certificateBodies(t testing.TB) []certificateBody {
	cert, key := bundleOf(t, ecKey(t, elliptic.P256()))
	other, _ := bundleOf(t, ecKey(t, elliptic.P384()))
	retyped := strings.ReplaceAll(cert, " CERTIFICATE", " X509 CRL")
	long := strings.Replace(cert, "\n", "\n"+strings.Repeat("\n", maxCertificateBody), 1)
	const no = "CertificateString"
	return []certificateBody{
		{"a certificate", posting(cert), Passed, ""},
		{"other text before it and white space after", posting("Subject: c\r\n" + cert + " \n"), Passed, ""},
		{"a property of the client's own", strings.Replace(posting(cert), "{", `{"UefiSignatureOwner":"x",`, 1), Passed, ""},
		{"its key after it", posting(cert + key), FormatError, no},
		{"its key alone", posting(key), FormatError, no},
		{"two certificates", posting(cert + other), FormatError, no},
		{"a certificate that says it is no certificate", posting(retyped), FormatError, no},
		{"no PEM", posting("x"), FormatError, no},
		{"a certificate cut short", posting(cert[:100] + cert[164:]), FormatError, no},
		{"another type", strings.Replace(posting(cert), `"PEM"`, `"PKCS7"`, 1), NotInList, "CertificateType"},
		{"no type", `{"CertificateString":"x"}`, Unjudged, "CertificateType"},
		{"nothing", `{}`, Unjudged, no},
		{"a number", `{"CertificateString":7,"CertificateType":"PEM"}`, TypeError, no},
		{"a type of null", `{"CertificateString":"x","CertificateType":null}`, TypeError, "CertificateType"},
		{"no object", `[]`, Malformed, ""},
		{"past the bound", posting(long), Malformed, ""},
	}
}

type certificateBody struct {
	name, body string
	v          Verdict
	prop       string
}

func TestCertified(t *testing.T) {
	for _, c := range certificateBodies(t) {
		got, v, prop := certified([]byte(c.body))
		if v != c.v || prop != c.prop || (got.text != "") != (v == Passed) {
			t.Errorf("%s: read as %.40q %v %q, want %v %q", c.name, got.text, v, prop, c.v, c.prop)
		}
	}
	small, _ := bundleOf(t, rsaKey(t, 1024))
	if _, err := oneCertificate(small); err != nil {
		t.Errorf("a certificate of an old key = %v, want it taken", err)
	}
	key := ecKey(t, elliptic.P256())
	tmpl := x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: strings.Repeat("c", maxValue/2)}}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	long := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	if _, v, _ := certified([]byte(posting(long))); v != FormatError {
		t.Errorf("a certificate past a stored value's bound is read as %v, want it refused", v)
	}
}

func TestNamed(t *testing.T) {
	got := named(pkix.Name{CommonName: "n", Organization: []string{"o", "p"}, Country: []string{""}})
	if want := map[string]string{"CommonName": "n", "Organization": "o"}; !maps.Equal(got, want) {
		t.Errorf("named = %v, want %v", got, want)
	}
}

// FuzzCertified holds the reader of a posted certificate to its bounds: what it takes is one certificate and no key, which reads
// back as itself within a stored value's bound, and what it refuses names one of the two properties, or none.
func FuzzCertified(f *testing.F) {
	for _, c := range certificateBodies(f) {
		f.Add([]byte(c.body))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		got, v, prop := certified(body)
		text := got.text
		if v != Passed {
			if text != "" || !slices.Contains([]string{"", "CertificateString", "CertificateType"}, prop) {
				t.Fatalf("a refusal handed back %q naming %q", text, prop)
			}
			return
		}
		again, err := oneCertificate(text)
		if err != nil || again.text != text || len(body) > maxCertificateBody || len(quotedText(text)) > maxValue ||
			strings.Count(text, "-----BEGIN ") != 1 {
			t.Fatalf("took %q, which reads back as %q, %v", text, again.text, err)
		}
	})
}
