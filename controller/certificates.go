// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// CertificateCollection is a collection that a client posts certificates to and deletes them from. The controller keeps them in
// its configuration store, each at the certificateString of its member: the text of one added, null for a captured one that is
// gone, and certificateSpent for the last one added, once that is gone.
type CertificateCollection struct {
	Path string // as captured
	Most int    // the most it holds, the captured ones among them
	// Component and Choice are the choice, of false and true, that says whether it holds any; "" for none.
	Component, Choice string
	// Task has one that is added answered with a Task, which runs until that choice is in effect.
	Task bool
}

const (
	certificateString = "/CertificateString"
	// certificateSpent keeps the highest id that a collection gave from being given again.
	certificateSpent = `""`
	// certificateAllow is the Allow of a certificate that says none of its own.
	certificateAllow = "GET, DELETE"
	// maxCertificateBody is the most bytes of a POST of a certificate, whose line ends may be written longer than they are kept.
	maxCertificateBody = 2 * maxValue
)

// certificate is one certificate, and its text as PEM.
type certificate struct {
	text string
	*x509.Certificate
}

var errCertificate = errors.New("controller: not one certificate that fits")

// oneCertificate reads text, the PEM of one certificate and nothing after it, a private key least of all. It refuses one that
// would be past a stored value's bound.
func oneCertificate(text string) (certificate, error) {
	b, rest := pem.Decode([]byte(text))
	if b == nil || b.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) > 0 {
		return certificate{}, errCertificate
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return certificate{}, err
	}
	kept := string(pem.EncodeToMemory(&pem.Block{Type: b.Type, Bytes: b.Bytes}))
	if len(quotedText(kept)) > maxValue {
		return certificate{}, errCertificate
	}
	return certificate{kept, c}, nil
}

func quotedText(text string) json.RawMessage {
	b, _ := json.Marshal(text) // a string
	return b
}

// certified is the certificate that the body of a POST gives, as it is kept, or the verdict that refuses it and the property it
// refuses, as subscribed gives them. It has no use for any other property.
func certified(body []byte) (cert certificate, v Verdict, prop string) {
	got, v, prop := textsOf(body, maxCertificateBody, "CertificateString", "CertificateType")
	if v != Passed {
		return certificate{}, v, prop
	}
	for _, name := range []string{"CertificateString", "CertificateType"} {
		if _, ok := got[name]; !ok {
			return certificate{}, Unjudged, name
		}
	}
	if got["CertificateType"] != "PEM" {
		return certificate{}, NotInList, "CertificateType"
	}
	cert, err := oneCertificate(got["CertificateString"])
	if err != nil {
		return certificate{}, FormatError, "CertificateString"
	}
	return cert, Passed, ""
}

// collected is the collection of certificates that p names, or names a member of, be it one that is gone; nil for none, as for
// what the capture holds below a collection and does not list.
func (s *Sim) collected(p string) (of *CertificateCollection, member bool) {
	if s.writeRules == nil {
		return nil, false
	}
	p = strings.TrimSuffix(p, "/")
	for i, c := range s.writeRules.Certificates {
		id, below := strings.CutPrefix(p, c.Path+"/")
		if p != c.Path && (!below || strings.Contains(id, "/")) {
			continue
		}
		if _, there := s.src.Captured(p); below && there && !slices.Contains(s.capturedIn(&c), p) {
			return nil, false
		}
		return &s.writeRules.Certificates[i], below
	}
	return nil, false
}

// capturedIn are the paths of the certificates of c captured.
func (s *Sim) capturedIn(c *CertificateCollection) []string {
	res, _ := s.src.Captured(c.Path)
	var out []string
	for _, it := range memberItems(res.Body) {
		out = append(out, memberID(it))
	}
	return out
}

// members are the paths of the certificates of c captured, and of those of them and of those added that it holds by store.
func (s *Sim) members(c *CertificateCollection, store []StoredValue) (captured, held []string) {
	captured = s.capturedIn(c)
	at := lookup(store)
	for _, p := range captured {
		if _, gone := at(Place{p, certificateString}); !gone {
			held = append(held, p)
		}
	}
	for _, k := range store {
		if of, _ := s.collected(k.Path); of == c && !slices.Contains(captured, k.Path) && !spent(k) {
			held = append(held, k.Path)
		}
	}
	return captured, held
}

// spent says whether k keeps the id of a certificate that is gone.
func spent(k StoredValue) bool {
	return k.Pointer == certificateString && string(k.Value) == certificateSpent
}

// lastID is the highest id that c has had, by its captured certificates and by store.
func (s *Sim) lastID(c *CertificateCollection, captured []string, store []StoredValue) int {
	last := 0
	for _, p := range captured {
		last = max(last, certificateID(p))
	}
	for _, k := range store {
		if of, _ := s.collected(k.Path); of == c {
			last = max(last, certificateID(k.Path))
		}
	}
	return last
}

// certificateID is the number that names the certificate at p, 0 for none.
func certificateID(p string) int {
	n, _ := strconv.Atoi(lastSegment(p))
	return n
}

// uncertify takes the certificate added at p from the store, which keeps its id where that is the last that c gave.
func (s *Sim) uncertify(c *CertificateCollection, p string, last bool) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.store = slices.DeleteFunc(s.store, func(k StoredValue) bool {
		if k.Path == p {
			return true
		}
		of, _ := s.collected(k.Path)
		return last && of == c && spent(k)
	})
	if last {
		s.put([]StoredValue{{Place{p, certificateString}, json.RawMessage(certificateSpent)}})
	}
}

// memberHead is the head of the certificate at p: the captured one, where that says what it allows.
func (s *Sim) memberHead(p string) []wire.Header {
	if res, _ := s.src.Captured(p); len(wire.Values(res.Header, "Allow")) > 0 {
		return res.Header
	}
	return []wire.Header{{Name: "Allow", Value: certificateAllow}}
}

// certificates answers a write of a collection of certificates or a member of one: a POST of the collection adds one, and a
// DELETE of a member takes it away. It reports false for any other path.
func (s *Sim) certificates(r *Request, now time.Time) (Answer, bool) {
	c, member := s.collected(r.Path)
	if c == nil {
		return Answer{}, false
	}
	f, store, at := s.writeRules.Forms, s.storeNow(), strings.TrimSuffix(r.Path, "/")
	captured, held := s.members(c, store)
	switch {
	case !member && r.Method == http.MethodPost:
	case member && !slices.Contains(held, at):
		return s.missing(r.Path, now), true
	case member && r.Method == http.MethodDelete && Allows(s.memberHead(at), http.MethodDelete):
		if len(held) == 1 {
			if bad := s.holdsAny(c, "false"); bad != nil {
				return s.reply(*bad, now, ""), true
			}
		}
		if slices.Contains(captured, at) {
			s.keep([]StoredValue{{Place{at, certificateString}, json.RawMessage("null")}})
		} else {
			s.uncertify(c, at, certificateID(at) == s.lastID(c, captured, store))
		}
		return s.reply(f.Done.V, now, ""), true
	default:
		res, _ := s.src.Captured(c.Path)
		if member {
			res.Header = s.memberHead(at)
		}
		a := s.notAllowed(r.Method, res)
		a.Header = s.dated(a.Header, now)
		return a, true
	}
	cert, v, prop := certified(r.Body)
	switch {
	case v == Unjudged:
		return s.reply(f.Missing.V, now, prop, prop), true
	case v != Passed:
		return s.reply(*s.verdict(v), now, prop, "", prop), true
	case len(held) >= c.Most:
		return s.reply(f.Limit.V, now, ""), true
	}
	if bad := s.holdsAny(c, "true"); bad != nil {
		return s.reply(*bad, now, ""), true
	}
	for id, there := s.lastID(c, captured, store)+1, true; there; id++ {
		at = c.Path + "/" + strconv.Itoa(id)
		_, there = s.src.Captured(at)
	}
	s.keep([]StoredValue{{Place{at, certificateString}, quotedText(cert.text)}})
	if c.Task {
		return s.accepted(s.updates.Await(c.Component, c.Choice, "true", "Certificate Enrollment", now), now), true
	}
	h := append(s.dated(typed(s.src.Head(), profile.Redfish), now), wire.Header{Name: "Location", Value: at})
	return Answer{Status: http.StatusCreated, Header: h, Body: certificateView(at, cert)}, true
}

// holdsAny has the machine stage in c's choice whether the collection holds any certificate, and gives the refusal of that. A
// choice that is on its way there is left alone: staged again, it would wait for all of its resets anew.
func (s *Sim) holdsAny(c *CertificateCollection, any string) *profile.Refusal {
	if c.Choice == "" {
		return nil
	}
	if s.holdsNext(c) == any {
		return nil
	}
	r := s.actOn(machine.Choose{Component: c.Component, Choice: c.Choice, Slot: statekey.Pending, Value: any})
	if r.Outcome == machine.Applied {
		return nil
	}
	bad := s.refusedBy(r)
	return &bad
}

// holdsNext is the choice of c as the next boot has it.
func (s *Sim) holdsNext(c *CertificateCollection) string {
	view := s.m.View()
	next, staged := view.Value(statekey.Slot(c.Component, c.Choice, statekey.Pending))
	if !staged {
		next, _ = view.Value(statekey.Slot(c.Component, c.Choice, statekey.Active))
	}
	return next.Text
}

// certificatesAt is resourceOf for a collection of certificates and its members.
func (s *Sim) certificatesAt(p string, view View) (res Resource, held, mine bool) {
	c, member := s.collected(p)
	if c == nil {
		return Resource{}, false, false
	}
	store, p := s.storeAt(view), strings.TrimSuffix(p, "/")
	captured, holds := s.members(c, store)
	coll, _ := s.src.Captured(c.Path)
	res = Resource{Status: http.StatusOK, Header: untagged(coll.Header)}
	switch {
	case !member && slices.Equal(captured, holds), member && slices.Contains(captured, p) && slices.Contains(holds, p):
		return Resource{}, true, true // as captured
	case !member:
		items := make([][]byte, len(holds))
		for i, at := range holds {
			items[i] = ref(at)
		}
		res.Body = withMembers(withoutMember(coll.Body, linkName), items)
	case slices.Contains(holds, p):
		for i, h := range res.Header {
			if strings.EqualFold(h.Name, "Allow") {
				res.Header[i].Value = certificateAllow
			}
		}
		var text string
		v, _ := lookup(store)(Place{p, certificateString})
		_ = json.Unmarshal(v, &text)
		cert, err := oneCertificate(text)
		if err != nil {
			panic("controller: a certificate kept that is none")
		}
		res.Body = certificateView(p, cert)
	default:
		return Resource{}, false, true
	}
	return res, true, true
}

// certificateView is c as a client reads it at path.
func certificateView(path string, c certificate) []byte {
	id := lastSegment(path)
	b, _ := json.Marshal(struct {
		ODataID           string            `json:"@odata.id"`
		ODataType         string            `json:"@odata.type"`
		ID                string            `json:"Id"`
		Name              string            `json:"Name"`
		CertificateString string            `json:"CertificateString"`
		CertificateType   string            `json:"CertificateType"`
		Issuer            map[string]string `json:"Issuer"`
		Subject           map[string]string `json:"Subject"`
		ValidNotBefore    string            `json:"ValidNotBefore"`
		ValidNotAfter     string            `json:"ValidNotAfter"`
	}{path, "#Certificate.v1_0_0.Certificate", id, "Certificate " + id, c.text, "PEM", named(c.Issuer), named(c.Subject),
		c.NotBefore.UTC().Format(time.RFC3339), c.NotAfter.UTC().Format(time.RFC3339)})
	return b
}

// named is n as a client reads it, the first of each part it has.
func named(n pkix.Name) map[string]string {
	out := map[string]string{}
	for part, all := range map[string][]string{"CommonName": {n.CommonName}, "Organization": n.Organization,
		"OrganizationalUnit": n.OrganizationalUnit, "Country": n.Country, "State": n.Province, "City": n.Locality} {
		if len(all) > 0 && all[0] != "" {
			out[part] = all[0]
		}
	}
	return out
}

// restorableCertificates says whether the store holds in each collection of certificates only what a client can have left there.
func (s *Sim) restorableCertificates(store []StoredValue) bool {
	last := map[*CertificateCollection]bool{}
	for _, k := range store {
		c, _ := s.collected(k.Path)
		if c == nil {
			continue
		}
		captured, held := s.members(c, store)
		if k.Pointer != certificateString || len(held) > c.Most {
			return false
		}
		if slices.Contains(captured, k.Path) {
			if string(k.Value) != "null" || !Allows(s.memberHead(k.Path), http.MethodDelete) {
				return false
			}
			continue
		}
		var text string
		id := lastSegment(k.Path)
		n, err := strconv.Atoi(id)
		if err != nil || n < 1 || strconv.Itoa(n) != id || k.Path != c.Path+"/"+id || json.Unmarshal(k.Value, &text) != nil {
			return false
		}
		if spent(k) {
			if last[c] {
				return false
			}
			last[c] = true
			continue
		}
		if one, err := oneCertificate(text); err != nil || one.text != text {
			return false
		}
	}
	return true
}

// fitCertificates is store without the last ids that another level's collections gave, where this one has no such collection or
// captured a certificate there.
func (s *Sim) fitCertificates(store []StoredValue) []StoredValue {
	return slices.DeleteFunc(slices.Clone(store), func(k StoredValue) bool {
		c, _ := s.collected(k.Path)
		return spent(k) && (c == nil || slices.Contains(s.capturedIn(c), k.Path))
	})
}
