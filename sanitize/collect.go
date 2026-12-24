// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"crypto/x509"
	"encoding/asn1"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/scan"
)

const (
	maxValues = 1 << 20
	// maxValueBytes bounds the bytes of the values collected, which bounds the sweep's matcher.
	maxValueBytes = 16 << 20
	// maxMembers bounds the distinct member names collected.
	maxMembers  = 1 << 20
	sessionPath = "SessionService/Sessions/"
	typeEntry   = "LogEntry"
	typeEntries = "LogEntryCollection"
)

var errTooMany = errors.New("too many identifiers in the input")

// pathOf is a URL without its query.
func pathOf(url string) string {
	if i := strings.IndexByte(url, '?'); i >= 0 {
		return url[:i]
	}
	return url
}

// verbatimURL says whether a request URL names a schema or registry document, which no rule reads.
func verbatimURL(url string) bool {
	p := pathOf(url)
	return p == "/redfish/v1/$metadata" || p == "/redfish/v1/odata" || strings.HasPrefix(p, "/redfish/v1/Registries/") ||
		strings.HasPrefix(p, "/redfish/v1/JsonSchemas/") || strings.HasPrefix(p, "/redfish/v1/Schemas/") || biosRegistry(p)
}

// biosRegistry says whether a path is where a vendor serves a system's BIOS attribute registry, under its Bios.
func biosRegistry(p string) bool {
	rest, ok := strings.CutPrefix(p, "/redfish/v1/Systems/")
	segs := strings.Split(rest, "/")
	return ok && len(segs) == 3 && segs[0] != "" && segs[0] != "." && segs[0] != ".." && segs[1] == "Bios" &&
		segs[2] == "BiosRegistry"
}

// registryPath says whether a URL is where registries are served: under the service's registries, or the
// registries a BMC serves beside the service.
func registryPath(url string) bool {
	p := pathOf(url)
	return strings.HasPrefix(p, "/redfish/v1/Registries/") || strings.HasPrefix(p, "/registries/") || biosRegistry(p)
}

// registryType says whether a body's type is a registry's.
func registryType(body []byte) bool {
	t, _ := rules.TypeOf(body)
	return t == "AttributeRegistry" || t == "MessageRegistry"
}

// misplacedRegistry says whether a JSON body is typed a registry but served outside the registries, so it is
// sanitized as any body and noted.
func misplacedRegistry(url string, body []byte) bool { return !registryPath(url) && registryType(body) }

// verbatimBody says whether a body served at url is a schema or registry document: by its URL, or by a registry's
// type where registries are served. A root that names its JSON Schema makes it none elsewhere.
func verbatimBody(url string, body []byte) bool {
	if verbatimURL(url) {
		return true
	}
	_, _, registry := rootOf(body)
	return registry && registryPath(url)
}

// misplacedSchema says whether a JSON body's root names its JSON Schema and no resource, though it is served
// outside the schemas, so it is sanitized as any body and noted.
func misplacedSchema(url string, body []byte) bool {
	schema, resource, _ := rootOf(body)
	return schema && !resource && !verbatimURL(url)
}

// rootOf reads a JSON object's root members: whether one names its JSON Schema, whether one makes it a resource, and
// whether its type, the first read, is a registry's.
func rootOf(body []byte) (schema, resource, registry bool) {
	d := jsonDecoder(body)
	if tok, err := d.ReadToken(); err != nil || tok.Kind() != '{' {
		return false, false, false
	}
	for d.PeekKind() != '}' {
		name, err := d.ReadToken()
		if err != nil {
			return false, false, false
		}
		switch name.String() {
		case "$schema", "$id":
			schema = true
		case "@odata.id":
			resource = true
		case "@odata.type":
			resource = true
			if d.PeekKind() == '"' {
				v, err := d.ReadToken()
				if err != nil {
					return false, false, false
				}
				if t := strings.TrimPrefix(v.String(), "#"); strings.HasSuffix(t, ".AttributeRegistry") ||
					strings.HasSuffix(t, ".MessageRegistry") {
					return schema, true, true
				}
				continue
			}
		}
		if err := d.SkipValue(); err != nil {
			return false, false, false
		}
	}
	return schema, resource, false
}

// collector gathers every original of the input, in the order the input is read.
type collector struct {
	set       *rules.Set
	list      []identity.Original
	seen      map[identity.Original]bool
	fallbacks map[string]bool
	bytes     int
	types     map[int]string
	names     names
	vocab     *rules.Vocabulary
	values    map[string]bool            // lower-case strings that members of the vocabulary hold alone
	vendors   map[string]bool            // lower-case OEM namespace names and Model values
	live      map[string]bool            // the input's shapes outside its registries and schemas, by shapeKey
	oem       map[string]bool            // the input's OEM namespace names
	named     map[string]bool            // lower-case name and account originals a rule, a target or a URL gave
	verbatim  map[int]bool               // the requests whose body is a schema or registry document
	dropped   map[int]bool               // the log entries truncation drops, by request
	cleared   map[int]bool               // the log entry collections it empties
	carried   map[identity.Original]bool // the originals an identity map flags as words
	carriedAt []int                      // where each line of an identity map stands in list
	// secrets are the strong credentials found, added once the input is read, unless one is protected: the segment
	// of a resource's path, an Id or a vocabulary member's value, which a sweep through the output would wreck.
	secrets   []string
	found     map[string]bool
	protected map[string]bool
	guarded   int // the bytes protected holds
	// pending and pendingBytes are the originals, and their bytes, held back in batches, not yet added.
	pending, pendingBytes int
	guards                *guards
	budget                *budget
	// classedAt is the offset of the last string of the body being read that a rule classed: its shapes are the rule's.
	classedAt int
	// sink, when set, holds what is added until its walk has read the rule's finds, so they come first.
	sink     *batch
	shapedAt map[identity.Original]int  // where each serial or session the shape scan gave stands in list
	shapedIP map[identity.Original]bool // the addresses only the shape scan collected
	// placed are the originals collected at each classed string of each body, by request and offset, which the
	// sweep must replace there; here is the body being read's.
	placed map[int]map[int][]identity.Original
	here   map[int][]identity.Original
	*attrIndex
	// passwords are the offsets of the values of the attributes a registry types Password, by request, each redacted
	// where it stands; secretsAt are the body being read's, and beside what tells of its values.
	beside    map[int]told
	passwords map[int]map[int]bool
	secretsAt map[int]bool
	// common are the passwords only a registry tells of that read as ordinary words or settings, lower case: each goes
	// too where a member named as a credential holds it alone, and nowhere else.
	common map[string]bool
	// aliases are the written forms of the classed originals held as read.
	aliases map[identity.Original][]string
	// classedBy are the rules that classed each secret, one past what a report lists, so it can say there were more.
	classedBy map[identity.Original][]rules.Origin
}

// maxClassedBy bounds the rules a kept secret's finding names.
const maxClassedBy = 4

func newCollector(set *rules.Set, vocab *rules.Vocabulary) *collector {
	return &collector{set: set, vocab: vocab, values: map[string]bool{}, vendors: map[string]bool{}, live: map[string]bool{},
		oem: map[string]bool{}, named: map[string]bool{},
		seen: map[identity.Original]bool{}, fallbacks: map[string]bool{}, types: map[int]string{},
		names: names{all: map[string]bool{}}, verbatim: map[int]bool{}, dropped: map[int]bool{}, cleared: map[int]bool{},
		carried: map[identity.Original]bool{}, found: map[string]bool{},
		protected: map[string]bool{}, guards: newGuards(), budget: newBudget(),
		shapedAt: map[identity.Original]int{}, shapedIP: map[identity.Original]bool{},
		placed: map[int]map[int][]identity.Original{}, passwords: map[int]map[int]bool{},
		common:    map[string]bool{},
		attrIndex: newAttrIndex(),
		aliases:   map[identity.Original][]string{},
		classedBy: map[identity.Original][]rules.Origin{}}
}

// secret notes a credential, to be added when strong and once the input is read.
func (c *collector) secret(v string) { c.secretIf(v, strong(v, c.vocab)) }

// secretIf takes v as a secret when take says so.
func (c *collector) secretIf(v string, take bool) {
	if take && !credential.Marked(v) && !c.found[v] {
		c.found[v] = true
		c.secrets = append(c.secrets, v)
	}
}

// protect records a string a credential may not be swept as.
func (c *collector) protect(v string) error {
	v = strings.ToLower(v)
	if v == "" || c.protected[v] {
		return nil
	}
	if c.guarded += len(v); len(c.protected) >= maxMembers || c.guarded > maxValueBytes {
		return errTooMany
	}
	c.protected[v] = true
	return nil
}

func (c *collector) protectPath(v string) error {
	if !strings.HasPrefix(v, "/redfish/") {
		return nil
	}
	path, _, _ := strings.Cut(v, "#")
	path, _, _ = strings.Cut(path, "?")
	for seg := range strings.SplitSeq(path, "/") {
		if err := c.protect(seg); err != nil {
			return err
		}
	}
	return nil
}

// addSecrets adds the strong credentials found that nothing protects.
func (c *collector) addSecrets() error {
	for _, v := range c.secrets {
		low := strings.ToLower(v)
		if c.protected[low] || c.values[low] {
			continue
		}
		if err := c.add(identity.Original{Class: identity.Secret, Value: v}); err != nil {
			return err
		}
	}
	return nil
}

func (c *collector) add(o identity.Original) error { return c.addFrom(o, false) }

// addFrom adds o, which the shape scan gave when shaped.
func (c *collector) addFrom(o identity.Original, shaped bool) error {
	if credential.Marked(o.Value) {
		return nil
	}
	if c.sink != nil {
		return c.sink.queue(c, o, shaped)
	}
	if c.seen[o] {
		if !shaped {
			delete(c.shapedIP, o)
		}
		return nil
	}
	twinned := o.Class.Twinned()
	if twinned {
		// The form a rule gives a value wins over the shape scan's, whichever is read first; a carried form wins
		// over both.
		twin := o
		twin.Shaped = !o.Shaped
		if c.seen[twin] {
			if i, ok := c.shapedAt[twin]; ok && !o.Shaped {
				c.list[i], c.seen[o] = o, true
				delete(c.shapedAt, twin)
			}
			return nil
		}
	}
	c.seen[o] = true
	c.bytes += len(o.Value)
	if len(c.list) >= valueLimit || c.bytes > valueByteLimit {
		return errTooMany
	}
	c.list = append(c.list, o)
	if twinned && o.Shaped {
		c.shapedAt[o] = len(c.list) - 1
	}
	if o.Class != identity.IP {
		return nil
	}
	if shaped {
		c.shapedIP[o] = true
	}
	if a, _, mapped, ok := identity.ParseAddr(o.Value); ok && mapped {
		return c.addFrom(identity.Original{Class: identity.IP, Value: a.String()}, shaped)
	}
	return nil
}

// carry adds the originals of an identity map, first of all, so each draws as it did when the map was made.
func (c *collector) carry(lines []mapLine) error {
	for _, l := range lines {
		o := l.original()
		if !c.carriable(o) || c.seen[o] {
			return errInput
		}
		if l.Word {
			c.carried[o] = true
		}
		c.carriedAt = append(c.carriedAt, len(c.list))
		if err := c.add(o); err != nil {
			return err
		}
	}
	clear(c.shapedAt)
	return nil
}

// alias notes the written forms of a classed original held as read, its query values redacted: as written, percent-
// encoded and with no scheme, each of which the sweep replaces with the original's pseudonym.
func (c *collector) alias(o identity.Original, written string) error {
	read := o.Value
	for _, f := range []string{written, url.PathEscape(written), url.QueryEscape(written), noScheme(written), noScheme(read)} {
		if f == read || slices.Contains(c.aliases[o], f) {
			continue
		}
		if c.bytes += len(f); c.bytes > maxValueBytes {
			return errTooMany
		}
		c.aliases[o] = append(c.aliases[o], f)
	}
	return nil
}

// noScheme is a URL without its scheme and //.
func noScheme(u string) string {
	if i := strings.Index(u, "://"); i >= 0 {
		return u[i+3:]
	}
	return u
}

// dropShapedIPv4 drops the IPv4 originals only the shape scan collected, which then stand as findings, and says
// whether there were any.
func (c *collector) dropShapedIPv4() bool {
	n := len(c.list)
	c.list = slices.DeleteFunc(c.list, func(o identity.Original) bool {
		a, _, _, ok := identity.ParseAddr(o.Value)
		return c.shapedIP[o] && ok && a.Is4()
	})
	return len(c.list) < n
}

// carriable says whether a map's original is one this run's collection could have made: of its class's shape and
// past the rules' guards.
func (c *collector) carriable(o identity.Original) bool {
	if !utf8.ValidString(o.Value) || c.set.Skip(o.Class, o.Value) {
		return false
	}
	return o.Class.Admits(o.Value)
}

func (c *collector) sessions(s string) error {
	for rest := s; ; {
		i := strings.Index(rest, sessionPath)
		if i < 0 {
			return nil
		}
		rest = rest[i+len(sessionPath):]
		id := rest
		if end := strings.IndexAny(rest, "/?#\"'<>;&,) \t\r\n\\"); end >= 0 {
			id = rest[:end]
		}
		if id != "" && !c.set.Skip(identity.Session, id) {
			if err := c.add(identity.Original{Class: identity.Session, Value: id}); err != nil {
				return err
			}
		}
	}
}

// addMember gathers a body's member names, lower case, under the bounds of what is read.
func (c *collector) addMember(v string) error {
	low := strings.ToLower(v)
	if !c.names.all[low] {
		if len(c.names.all) >= maxMembers {
			return errTooMany
		}
		c.names.all[low] = true
	}
	return nil
}

// memberNames gathers the member names of a JSON body.
func (c *collector) memberNames(body []byte) error {
	return eachJSONString(body, func(s rules.Leaf) error {
		if s.Name {
			return c.addMember(rules.Unquote(body[s.Start:s.End]))
		}
		return nil
	})
}

// certificate adds the names and addresses a collected certificate holds.
func (c *collector) certificate(text string) error {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	var values []string
	for _, n := range append(cert.Subject.Names, cert.Issuer.Names...) {
		if s, ok := n.Value.(string); ok && len(s) > 2 {
			values = append(values, s)
		}
	}
	values = append(values, cert.DNSNames...)
	values = append(values, cert.EmailAddresses...)
	for _, u := range cert.URIs {
		if h := u.Hostname(); h != "" {
			if a, _, _, ok := identity.ParseAddr(h); ok {
				if !identity.Kept(a) {
					if err := c.add(identity.Original{Class: identity.IP, Value: h}); err != nil {
						return err
					}
				}
				continue
			}
			values = append(values, h)
		}
	}
	for _, v := range values {
		if strings.Trim(v, ".") != "" && !c.set.Skip(identity.Name, v) {
			if err := c.add(identity.Original{Class: identity.Name, Value: v}); err != nil {
				return err
			}
		}
	}
	for _, ip := range cert.IPAddresses {
		if a, ok := netip.AddrFromSlice(ip); ok && !identity.Kept(a.Unmap()) {
			if err := c.add(identity.Original{Class: identity.IP, Value: a.Unmap().String()}); err != nil {
				return err
			}
		}
	}
	return nil
}

// value adds a string a member of the vocabulary holds, which only bounds how much is read: it can make an
// original a word.
func (c *collector) value(v string) error { return c.note(c.values, v) }

// note adds a string, lower case, to one of the sets that make originals words, under the bounds of what is read.
func (c *collector) note(set map[string]bool, v string) error {
	v = strings.ToLower(v)
	if set[v] {
		return nil
	}
	if c.bytes += len(v); len(set) >= maxMembers || c.bytes > maxValueBytes {
		return errTooMany
	}
	set[v] = true
	return nil
}

// isWord says whether an original is an ordinary word: a name or an account equal, case aside, to a member name of
// the vocabulary, or to a string a member of the vocabulary holds alone that no rule, target or URL also gave as a
// name or an account, so only a certificate's; a serial equal to a member name of the vocabulary; or a secret equal,
// case aside, to a member name of the vocabulary or to such a string.
func (c *collector) isWord(o identity.Original) bool {
	if c.carried[o] {
		return true
	}
	low := strings.ToLower(o.Value)
	switch {
	case o.Class == identity.Serial:
		return !o.Number && !o.Shaped && c.vocab.HasFold(o.Value)
	case o.Class.Named() || o.Class == identity.Secret:
		// A secret a rule classed is a word too: sweeping it where a string holds it alone would take every enum
		// value and Id that uses it.
		return c.vocab.HasFold(o.Value) || c.values[low] && !c.named[low]
	}
	return false
}

// isVendor says whether a lower-case name, no rule, target or URL gave, equals an OEM namespace or a Model value.
func (c *collector) isVendor(low string) bool { return c.vendors[low] && !c.named[low] }

// walk collects what the rules class in a body of the resource type typ, in the one pass that reads its strings
// to leaf. For the body of a request, top says to note too, by offset, the originals a rule collects at its strings,
// and the offset of the last string a rule classed.
func (c *collector) walk(set *rules.Set, typ string, body []byte, top bool, leaf func(rules.Leaf) error) error {
	var addErr error
	var certs, named, subject []string
	if top {
		c.classedAt, c.here, c.secretsAt = -1, map[int][]identity.Original{}, map[int]bool{}
	}
	_, err := set.ScanAs(body, typ, true, func(h rules.Hit) {
		if top && h.Kind != rules.Plain && h.Offset >= 0 {
			c.classedAt = h.Offset
			if h.Kind == rules.Identify && h.Original.Value != "" {
				c.here[h.Offset] = append(c.here[h.Offset], asRead(h.Original))
			}
		}
		if addErr != nil {
			return
		}
		if h.Kind == rules.Plain {
			addErr = c.value(h.Value)
			return
		}
		if h.Kind != rules.Identify {
			return
		}
		written := h.Original.Value
		if h.Original = asRead(h.Original); h.Original.Value != written {
			if addErr = c.alias(h.Original, written); addErr != nil {
				return
			}
		}
		if h.Fallback {
			c.fallbacks[string(h.Original.Class)+"\x00"+h.Original.Value] = true
		}
		if by := c.classedBy[h.Original]; h.Original.Class == identity.Secret && len(by) <= maxClassedBy &&
			!slices.Contains(by, h.Rule) {
			c.classedBy[h.Original] = append(by, h.Rule)
		}
		switch class := h.Original.Class; {
		case class == identity.Cert:
			certs = append(certs, h.Original.Value)
		case class.Named():
			if slices.Contains(h.Names, "Subject") || slices.Contains(h.Names, "Issuer") {
				subject = append(subject, strings.ToLower(h.Original.Value))
			} else {
				named = append(named, strings.ToLower(h.Original.Value))
			}
		}
		addErr = c.add(h.Original)
	}, leaf)
	if err = errors.Join(err, addErr); err != nil {
		return err
	}
	// A certificate's subject and issuer values are names a Manufacturer value can make words.
	if typ != "Certificate" {
		named = append(named, subject...)
	}
	for _, n := range named {
		c.named[n] = true
	}
	for _, t := range certs {
		if err := c.certificate(t); err != nil {
			return err
		}
	}
	return nil
}

// text collects what a string holds that no rule names: the MACs, addresses and partition GUIDs of device paths and
// boot options and of URLs, the hosts of URLs and their strong credentials and query values, and the documents it
// holds as JSON.
func (c *collector) text(set *rules.Set, typ, member, v string, depth int) error {
	url, err := c.urls(v)
	if err != nil {
		return err
	}
	found := set.Parts(typ, member, v)
	if shapeMember(member) || url || strings.Contains(v, "://") {
		found = append(found, freeText(v)...)
	}
	if bootOrder(member) {
		found = append(found, bareMACs(v)...)
	}
	for _, o := range found {
		if err := c.addUnskipped(o); err != nil {
			return err
		}
	}
	if depth >= maxEmbedded {
		return nil
	}
	inner, ok := embeddedJSON(v)
	if !ok {
		return nil
	}
	_, err = c.scan(set, typ, inner, depth+1)
	return err
}

func (c *collector) addUnskipped(o identity.Original) error {
	if c.set.Skip(o.Class, o.Value) {
		return nil
	}
	return c.add(o)
}

// urls collects the hosts of the URLs a text holds and their strong credentials and query values, and says
// whether it holds any URL part.
func (c *collector) urls(v string) (bool, error) {
	url := false
	err := urlParts(v, func(p urlPart) error {
		url = true
		if p.kind == partHost {
			if o, ok := hostOriginal(v[p.at:p.end]); ok {
				c.named[strings.ToLower(o.Value)] = true
				return c.addUnskipped(o)
			}
			return nil
		}
		c.secret(partValue(v[p.at:p.end], p.kind))
		return nil
	})
	return url, err
}

// credential collects the credentials a header holds, each echoed one a secret so an echo elsewhere is swept; the
// header itself is redacted where it stands.
func (c *collector) credential(name, v string) error {
	for _, p := range credential.Secrets(name, v, c.set.CredentialHeaders()) {
		c.secretIf(p, echoed(p, c.vocab))
	}
	if !credential.Header(name, c.set.CredentialHeaders()) && secretHeader(c.set, name) && !credential.Challenge(name) {
		c.secretIf(v, echoed(v, c.vocab))
	}
	return nil
}

// secretHeader says whether a header's name says it holds a secret: a credential header, a name that holds token, auth,
// cookie or session, or one that would be a credential's in a body. The CORS answer of whether a browser may send
// credentials holds none: its value is the word true, which would be swept from everything beside it.
func secretHeader(set *rules.Set, name string) bool {
	return credential.Named(credential.HeaderName, name) || credential.Header(name, set.CredentialHeaders()) ||
		credMember(name) && !strings.EqualFold(name, "Access-Control-Allow-Credentials")
}

// field collects what a field of the format holds: its sessions, its URLs and the shapes in a pseudonym's form.
// The other shapes stay findings.
func (c *collector) field(s string) error {
	if err := c.sessions(s); err != nil {
		return err
	}
	if err := c.shapes(s, strings.HasPrefix(s, "/"), false); err != nil {
		return err
	}
	_, err := c.urls(s)
	return err
}

// header collects what a header's value holds; an entity tag's digits are no identifier, so its shapes are left.
func (c *collector) header(name, v string) error {
	if !etagNames[strings.ToLower(name)] {
		return c.field(v)
	}
	if err := c.sessions(v); err != nil {
		return err
	}
	_, err := c.urls(v)
	return err
}

// batch is the originals added to a collector, in order, which it takes when flushed.
type batch struct {
	list []queued
	at   map[identity.Original]int // each original's place in list
}

type queued struct {
	o      identity.Original
	shaped bool
}

// valueLimit and valueByteLimit are the most originals and bytes of them a collector takes, which tests lower.
var (
	valueLimit     = maxValues
	valueByteLimit = maxValueBytes
)

// queue holds o back, unless the collector already has it, which add would pass over. An original held twice is held
// once, where it was first, as shaped only if every time was: that is what adding it each time leaves. Everything
// held, in every batch of a body and the documents in it, counts with what the collector holds against its bounds,
// so a run refuses as it would adding each at once.
func (b *batch) queue(c *collector, o identity.Original, shaped bool) error {
	if c.seen[o] {
		if !shaped {
			delete(c.shapedIP, o)
		}
		return nil
	}
	if i, ok := b.at[o]; ok {
		b.list[i].shaped = b.list[i].shaped && shaped
		return nil
	}
	if len(c.list)+c.pending >= valueLimit || c.bytes+c.pendingBytes+len(o.Value) > valueByteLimit {
		return errTooMany
	}
	if b.at == nil {
		b.at = map[identity.Original]int{}
	}
	b.at[o] = len(b.list)
	b.list = append(b.list, queued{o, shaped})
	c.pending, c.pendingBytes = c.pending+1, c.pendingBytes+len(o.Value)
	return nil
}

// flush adds what the batch holds, in the order it was queued.
func (c *collector) flush(b *batch) error {
	for _, q := range b.list {
		c.pending, c.pendingBytes = c.pending-1, c.pendingBytes-len(q.o.Value)
		if err := c.addFrom(q.o, q.shaped); err != nil {
			return err
		}
	}
	return nil
}

// scan collects what a JSON document holds, in the one pass that reads it: what its rules class, then what its
// strings hold that no rule names, then the sessions they name, whatever order the pass meets them in. typ is the
// resource type of a body, and of the document an embedded one is in; depth is 0 for a body. It says the body's type.
func (c *collector) scan(set *rules.Set, typ string, body []byte, depth int) (string, error) {
	own, err := rules.TypeOf(body)
	if err != nil {
		return "", err
	}
	if depth == 0 {
		typ = own
	}
	outer := c.sink
	var found, sessions batch
	err = c.walk(set, own, body, depth == 0, func(s rules.Leaf) error {
		c.sink = &found
		err := c.each(set, typ, body, depth, s)
		if err == nil && depth == 0 {
			c.sink = &sessions
			err = c.sessionsIn(body, s)
		}
		c.sink = outer
		return err
	})
	if err != nil {
		return "", err
	}
	if err := c.flush(&found); err != nil {
		return "", err
	}
	return typ, c.flush(&sessions)
}

// sessionsIn collects the sessions a string of a body names, and gathers the body's member names.
func (c *collector) sessionsIn(body []byte, s rules.Leaf) error {
	if s.Number {
		return nil
	}
	v := rules.Unquote(body[s.Start:s.End])
	if s.Name {
		if err := c.addMember(v); err != nil {
			return err
		}
	}
	if strings.Contains(v, "Sessions") {
		return c.sessions(v)
	}
	return nil
}

// each collects what a string of a body holds that no rule names.
func (c *collector) each(set *rules.Set, typ string, body []byte, depth int, s rules.Leaf) error {
	// A member name is never rewritten, but an original collected is noted where one holds it.
	if s.Name && depth == 0 {
		if err := c.shapes(rules.Unquote(body[s.Start:s.End]), false, false); err != nil {
			return err
		}
	}
	if s.Name && len(s.Names) > 1 && s.Names[len(s.Names)-2] == "Oem" {
		return c.note(c.vendors, rules.Unquote(body[s.Start:s.End]))
	}
	if s.Name || s.Number {
		return nil
	}
	v := rules.Unquote(body[s.Start:s.End])
	member := memberOf(s.Names, s.Index)
	if n := len(s.Names); member == "Model" && !s.Index[n-1] {
		if err := c.note(c.vendors, v); err != nil {
			return err
		}
	}
	last := ""
	if len(s.Names) > 0 {
		last = s.Names[len(s.Names)-1]
	}
	at := -1
	if depth == 0 {
		at = s.Start
	}
	if depth == 0 && !s.Ruled && v != "" && c.beside[s.Start] == toldTyped {
		if err := c.password(v, s.Start); err != nil {
			return err
		}
	}
	if last == "TaskMonitor" {
		if err := c.monitor(v, at); err != nil {
			return err
		}
	}
	if err := c.image(typ, last, v, at); err != nil {
		return err
	}
	if depth == 0 && c.classedAt != s.Start && last != "ETag" && last != "@odata.etag" {
		path := strings.HasPrefix(v, "/") || strings.HasPrefix(v, "./") || last == "@odata.id"
		if err := c.shapes(v, path, true); err != nil {
			return err
		}
	}
	if member == "Id" {
		if err := c.protect(v); err != nil {
			return err
		}
	}
	if err := c.protectPath(v); err != nil {
		return err
	}
	return c.text(set, typ, member, v, depth)
}

// password takes v, at offset at of a Bios body, as the password its registry says it is: redacted there whatever it is.
func (c *collector) password(v string, at int) error {
	if credential.Marked(v) {
		return nil
	}
	c.secretsAt[at], c.classedAt = true, at
	return c.echoes(v)
}

// echoes takes v, a password only a registry tells of, as one to sweep elsewhere: wherever it stands where it looks a
// secret, and else as one of common.
func (c *collector) echoes(v string) error {
	if !looksSecret(v, c.vocab) {
		return c.note(c.common, v)
	}
	return c.add(asRead(identity.Original{Class: identity.Secret, Value: v}))
}

// monitor collects the last segment of a task monitor's URL's path as a session, which is its token; a short
// segment, a number or a word is the monitor's name.
func (c *collector) monitor(v string, at int) error {
	if i := strings.IndexAny(v, "?#;"); i >= 0 {
		v = v[:i]
	}
	v = strings.TrimRight(v, "/")
	seg := v[strings.LastIndexByte(v, '/')+1:]
	if len(seg) < 16 || strings.Trim(seg, "0123456789") == "" || c.vocab.HasFold(seg) {
		return nil
	}
	return c.addAt(identity.Original{Class: identity.Session, Value: seg, Shaped: true}, at)
}

// addAt adds o, collected at offset at of the body being read, where the sweep must replace it; -1 is no place.
func (c *collector) addAt(o identity.Original, at int) error {
	if at >= 0 && c.here != nil {
		c.here[at] = append(c.here[at], o)
	}
	return c.add(o)
}

var leadingIPv4 = regexp.MustCompile(`^([0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3})(:[0-9]{1,5})?/`)

// image collects what a VirtualMedia Image value names: its path as a name drawn in the shape of an image's, and
// with no scheme the address, with or without a port, or the user and the host before a colon that start it, as
// its host. Redfish links and the hosts of public publishers are left alone.
func (c *collector) image(typ, member, v string, at int) error {
	first, _, _ := strings.Cut(v, "/")
	if typ != "VirtualMedia" || member != "Image" || v == "" || strings.HasPrefix(v, "/redfish/") || rules.PublicHost(first) {
		return nil
	}
	var path string
	switch {
	case strings.Contains(v, "://"):
		rest := v[strings.Index(v, "://")+3:]
		host, p, _ := strings.Cut(rest, "/")
		if rules.PublicHost(rules.Host(v)) || rules.PublicHost(host) {
			return nil
		}
		path = p
	case strings.HasPrefix(v, "//"):
		_, path, _ = strings.Cut(v[2:], "/")
	case strings.Contains(v, ":/"):
		rest, err := c.imageHost(v)
		if err != nil {
			return err
		}
		if path = strings.TrimPrefix(rest, "/"); rest == v {
			path = v[strings.Index(v, ":/")+2:]
		}
	default:
		var err error
		if path, err = c.imageHost(v); err != nil {
			return err
		}
	}
	if i := strings.IndexAny(path, "?;"); i >= 0 {
		path = path[:i]
	}
	if path == "" {
		return nil
	}
	c.named[strings.ToLower(path)] = true
	if o := (identity.Original{Class: identity.Name, Value: path, Shaped: true, Image: true}); !c.set.Skip(o.Class, o.Value) {
		return c.addAt(o, at)
	}
	return nil
}

// imageHost collects the host that starts an image value with no scheme, and returns the path after it: an
// address and its port, or a user and a host of at least two labels before a colon. With neither the value is
// all path.
func (c *collector) imageHost(v string) (string, error) {
	if m := leadingIPv4.FindStringSubmatch(v); m != nil {
		if a, _, _, ok := identity.ParseAddr(m[1]); ok && !identity.Kept(a) {
			return v[len(m[0]):], c.add(identity.Original{Class: identity.IP, Value: m[1]})
		}
		return v, nil
	}
	login, path, ok := strings.Cut(v, ":")
	user, host, hasUser := strings.Cut(login, "@")
	if !hasUser {
		user, host = "", login
	}
	o, isHost := hostOriginal(host)
	if !ok || strings.Contains(login, "/") || !strings.Contains(host, ".") || !isHost {
		return v, nil
	}
	c.named[strings.ToLower(o.Value)] = true
	if err := c.addUnskipped(o); err != nil {
		return "", err
	}
	if user != "" && !c.set.Skip(identity.Account, user) {
		if err := c.add(identity.Original{Class: identity.Account, Value: user}); err != nil {
			return "", err
		}
	}
	return path, nil
}

// shapes collects the shapes the scan would report in v, but those in the parts of its URLs that are redacted in
// place, as originals of their classes. With all false, it collects only those in a pseudonym's marked form: the
// input holds no pseudonyms, so each is an original, which the scan of the output would take for a pseudonym and
// leave unreported.
func (c *collector) shapes(v string, path, all bool) error {
	raw := scan.Raw(v, path)
	if len(raw) == 0 {
		return nil
	}
	var redacted [][2]int
	_ = urlParts(v, func(p urlPart) error {
		if p.kind != partHost {
			redacted = append(redacted, [2]int{p.at, p.end})
		}
		return nil
	})
	reported := map[scan.Found]bool{}
	for _, m := range scan.Matched(v, path) {
		reported[m] = true
	}
	for _, m := range raw {
		cl, ok := identity.OfShape(m.Matcher)
		marked := !reported[m]
		// A bare MAC is read only in a boot order, where it is collected as one; elsewhere twelve hex digits are as
		// often a part number, so it stays a finding.
		bare := m.Matcher == scan.MAC && len(m.Text) == 12
		if !ok || !marked && (!all || bare) || c.guards.skip(v, m) || within(redacted, m.At, m.At+len(m.Text)) {
			continue
		}
		o := identity.Original{Class: cl, Value: m.Text, Shaped: cl == identity.Serial}
		if cl == identity.IP {
			if plain, ok := identity.Unpad(o.Value); ok {
				o.Value = plain
			}
		}
		if !cl.Admits(o.Value) || c.set.Skip(o.Class, o.Value) {
			continue
		}
		if err := c.addFrom(o, true); err != nil {
			return err
		}
	}
	return nil
}

func (c *collector) body(i int, body []byte, set *rules.Set) error {
	c.beside = nil
	if c.sets(body) {
		c.beside = c.told(body, false, false)
	}
	typ, err := c.scan(set, "", body, 0)
	if err != nil {
		return err
	}
	c.types[i] = typ
	c.placed[i], c.here = c.here, nil
	if len(c.secretsAt) > 0 {
		c.passwords[i] = c.secretsAt
	}
	c.secretsAt = nil
	return nil
}

func (c *collector) host(target string) error {
	t := rules.Host(target)
	if t == "" {
		return nil
	}
	if a, _, _, ok := identity.ParseAddr(t); ok {
		if identity.Kept(a) {
			return nil
		}
		return c.add(identity.Original{Class: identity.IP, Value: t})
	}
	if c.set.Skip(identity.Name, t) {
		return nil
	}
	c.named[strings.ToLower(t)] = true
	return c.add(identity.Original{Class: identity.Name, Value: t})
}

// attr is one attribute of a distinguished name in RFC 4514 form: its type, its value unescaped, the separator
// after it, and whether the value was written in hex and could not be read as a string.
type attr struct {
	typ, value, sep string
	opaque          bool
}

func parseDN(s string) []attr {
	var out []attr
	var cur strings.Builder
	a := attr{}
	inValue, hexed := false, false
	flush := func(sep string) {
		v := cur.String()
		cur.Reset()
		a.sep = sep
		if hexed {
			raw, err := hex.DecodeString(strings.TrimPrefix(v, "#"))
			var str string
			if _, aerr := asn1.Unmarshal(raw, &str); err != nil || aerr != nil {
				a.opaque = true
			}
			v = str
		}
		a.value = v
		out = append(out, a)
		a, inValue, hexed = attr{}, false, false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == '\\' && i+2 < len(s) && isHexDigit(s[i+1]) && isHexDigit(s[i+2]):
			cur.WriteByte(unhex(s[i+1])<<4 | unhex(s[i+2]))
			i += 2
		case ch == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
		case !inValue && ch == '=':
			a.typ, inValue = cur.String(), true
			cur.Reset()
			hexed = i+1 < len(s) && s[i+1] == '#'
		case inValue && (ch == ',' || ch == '+'):
			flush(string(ch))
		default:
			cur.WriteByte(ch)
		}
	}
	if inValue || cur.Len() > 0 {
		if !inValue {
			a.typ = cur.String()
			cur.Reset()
		}
		flush("")
	}
	return out
}

// escapeDN writes a value as a distinguished name holds it.
func escapeDN(v string) string {
	var b strings.Builder
	for i := range len(v) {
		ch := v[i]
		if strings.IndexByte(",+\"\\<>;", ch) >= 0 || (ch == ' ' && (i == 0 || i == len(v)-1)) || (ch == '#' && i == 0) {
			b.WriteByte('\\')
		}
		b.WriteByte(ch)
	}
	return b.String()
}

// dn adds the attribute values of a distinguished name.
func (c *collector) dn(s string) error {
	for _, a := range parseDN(s) {
		if v := a.value; !a.opaque && len(v) > 2 && !c.set.Skip(identity.Name, v) {
			if err := c.add(identity.Original{Class: identity.Name, Value: v}); err != nil {
				return err
			}
		}
	}
	return nil
}
