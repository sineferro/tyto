// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/rules"
)

// CaptureRules are what a family says of its controllers and resources beyond how they answer: how the answering controller
// is told, which system names mark a relay, which paths a capture seeds, where the resources the platform key is read
// from are, and how the key is read.
type CaptureRules struct {
	Fingerprint Fingerprint       `yaml:"fingerprint,omitempty"`
	Seeds       []string          `yaml:"seeds,omitempty"` // absolute paths a capture reads beside the common ones
	Roles       map[string]string `yaml:"roles,omitempty"` // the path of each resource a rule names by role
	Key         KeyRule           `yaml:"key,omitempty"`
	Aliases     Aliases           `yaml:"aliases,omitempty"`
	// Sanitizer names the rule files a capture of the family applies when it sanitizes, in order, after base.
	Sanitizer []string `yaml:"sanitizerRules,omitempty"`
}

// Aliases are the members the alias rules read that a family names. With none named, the rule that reads it joins nothing.
type Aliases struct {
	SensorNumber string `yaml:"sensorNumber,omitempty"` // where a sensor resource gives its number, which a legacy member names
}

// Fingerprint is the marks that tell the controller of a 2xx answer, by the controller's id, and the rule for the
// answers the BMC makes itself.
type Fingerprint struct {
	Controllers map[string]Marks `yaml:"controllers,omitempty"`
	Generated   Generated        `yaml:"generated,omitempty"`
}

// Marks are what one controller's answers carry. A mark left out is not read of that controller.
type Marks struct {
	ETag    *int  `yaml:"etag,omitempty"`    // the hex digits of its ETag
	Bare    bool  `yaml:"bare,omitempty"`    // an answer with a charset and no ETag is its own
	Charset *bool `yaml:"charset,omitempty"` // whether its JSON types carry a charset parameter
	Pragma  *bool `yaml:"pragma,omitempty"`  // whether its answers carry a Pragma header
	// NameContains marks the controller as the relayed one: a system whose Name holds it is that controller's.
	NameContains string `yaml:"nameContains,omitempty"`
}

// Generated is the rule for an answer the BMC makes for a tree itself rather than relays: no ETag, a body over
// several lines and a path holding PathContains. Without a PathContains the family has none.
type Generated struct {
	PathContains string `yaml:"pathContains,omitempty"`
}

// KeyRule is where the platform key is read from: the image's name, which a pattern cuts into the parts of the image
// key, and the model and the board, each a member of a resource found by its role.
type KeyRule struct {
	Image ImageSource `yaml:"image,omitempty"`
	Model Source      `yaml:"model,omitempty"`
	Board Source      `yaml:"board,omitempty"`
	// Relays give the image key of a controller the BMC relays, by its id, as the image rule gives the BMC's.
	Relays map[string]ImageSource `yaml:"relays,omitempty"`
}

// Zero says whether the family names no key.
func (k KeyRule) Zero() bool {
	return k.Image == (ImageSource{}) && k.Model == (Source{}) && k.Board == (Source{}) && len(k.Relays) == 0
}

// Source is a member of the resource that plays Role in the family's roles. Its Pattern, where it has one, matches the
// whole value.
type Source struct {
	Role    string `yaml:"role,omitempty"`
	Pointer string `yaml:"pointer,omitempty"`
	Pattern string `yaml:"pattern,omitempty"`
	re      *regexp.Regexp
}

// ImageSource is the member that names the BMC image. Its pattern names the parts of an image key by its groups, among
// line, channel and version; the family's image rows give those parts and no others.
type ImageSource struct {
	Source `yaml:",inline"`
}

// The bounds on a family's rules.
const (
	maxRoles       = 32
	maxSeeds       = 256
	maxSanitizers  = 16
	maxRulePath    = 512
	maxPattern     = 1 << 10
	maxMark        = 256
	maxName        = 255
	maxETagDigits  = 64
	maxControllers = 16
	partLine       = "line"
	partChannel    = "channel"
	partVersion    = "version"
	rolePathRoot   = "/redfish/v1"
	bmcID          = "bmc"
)

// token is the shape of a name in an image key, and of each part an image name is cut into: it is shown in warnings,
// so a pattern a family gives cannot widen it.
var token = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Parts are the names of the parts of an image key the image pattern gives, in the order line, channel, version; none
// where the family has no image source.
func (k KeyRule) Parts() []string {
	if k.Image.re == nil {
		return nil
	}
	var parts []string
	for _, p := range []string{partLine, partChannel, partVersion} {
		if slices.Contains(k.Image.re.SubexpNames(), p) {
			parts = append(parts, p)
		}
	}
	return parts
}

// shown is the shape of a model or board name that may be shown: printable ASCII words, at most 64 characters.
var shown = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._ -]{0,63}$`)

// Matches says whether v is a name the member's pattern matches whole and that shows safely. A member with no pattern
// matches nothing.
func (s Source) Matches(v string) bool {
	return s.re != nil && s.re.MatchString(v) && shown.MatchString(v)
}

// Cut matches image as a whole against the pattern, an image of at most 255 bytes, and returns the parts its groups
// name, each in the shape of a token; the parts the pattern does not name are empty. ok is false for no match or a
// part out of shape.
func (i ImageSource) Cut(image string) (line, channel, version string, ok bool) {
	if i.re == nil || len(image) > maxName {
		return "", "", "", false
	}
	m := i.re.FindStringSubmatch(image)
	if m == nil {
		return "", "", "", false
	}
	for n, name := range i.re.SubexpNames() {
		if name == "" {
			continue
		}
		if !token.MatchString(m[n]) {
			return "", "", "", false
		}
		switch name {
		case partLine:
			line = m[n]
		case partChannel:
			channel = m[n]
		case partVersion:
			version = m[n]
		}
	}
	return line, channel, version, true
}

// check refuses rules a load could not use and readies the image pattern.
func (r *CaptureRules) check() error {
	if err := r.Fingerprint.check(); err != nil {
		return err
	}
	if len(r.Fingerprint.Generated.PathContains) > maxMark {
		return invalid("a generated path over 256 bytes")
	}
	if len(r.Seeds) > maxSeeds {
		return invalid("more than 256 seeds")
	}
	for _, s := range r.Seeds {
		if len(s) > maxRulePath || strings.ContainsAny(s, "?#") || !redfish.Seedable(s) {
			return invalid("a seed the crawl would not fetch")
		}
	}
	if len(r.Sanitizer) > maxSanitizers {
		return invalid("more than 16 rule files")
	}
	for i, n := range r.Sanitizer {
		if !rules.ValidName(n) || n == "base" || slices.Contains(r.Sanitizer[:i], n) {
			return invalid("a rule file name that is none a rule file has, is base, or is given twice")
		}
	}
	if len(r.Roles) > maxRoles {
		return invalid("more than 32 roles")
	}
	for role, p := range r.Roles {
		if !token.MatchString(role) || !resourcePath(p) {
			return invalid("a role or its path that is not a name and a resource path")
		}
	}
	if p := r.Aliases.SensorNumber; p != "" && !pointer(p) {
		return invalid("a sensor number that is no JSON Pointer")
	}
	return r.Key.check(r.Roles, r.Fingerprint.Controllers)
}

// resourcePath says whether p is the path of a resource under /redfish/v1 that the crawl would fetch: the crawl's own
// path checks refuse a dot or dot-dot segment, a byte outside ASCII and a control byte; there is also no query, no
// fragment and no trailing slash, and it holds no empty segment.
func resourcePath(p string) bool {
	rest, ok := strings.CutPrefix(p, rolePathRoot)
	if !ok || len(p) > maxRulePath || strings.HasSuffix(p, "/") || strings.ContainsAny(p, "?#") || !redfish.Seedable(p) {
		return false
	}
	return rest == "" || rest[0] == '/'
}

// pointer says whether p is a JSON Pointer of at most 256 bytes: ASCII with no control byte, and a tilde only as ~0 or ~1.
func pointer(p string) bool {
	if len(p) > maxMark || !strings.HasPrefix(p, "/") ||
		strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r > '~' }) {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] == '~' && (i+1 == len(p) || p[i+1] != '0' && p[i+1] != '1') {
			return false
		}
	}
	return true
}

// RelayName is what a system's Name holds where it is the relayed controller's, or "" where the family names none.
func (r CaptureRules) RelayName() string {
	for _, m := range r.Fingerprint.Controllers {
		if m.NameContains != "" {
			return m.NameContains
		}
	}
	return ""
}

func (f Fingerprint) check() error {
	if len(f.Controllers) > maxControllers {
		return invalid("more than 16 controllers with marks")
	}
	// Each value of a mark is one controller's, so that a mark tells the controllers apart.
	seen := map[string]bool{}
	claim := func(mark string) bool {
		dup := seen[mark]
		seen[mark] = true
		return dup
	}
	var charsets, pragmas, names int
	for id, m := range f.Controllers {
		if m.Charset != nil {
			charsets++
		}
		if m.Pragma != nil {
			pragmas++
		}
		if !token.MatchString(id) {
			return invalid("a controller id that is no token")
		}
		if m.NameContains != "" {
			names++
		}
		if m.NameContains != "" && !token.MatchString(m.NameContains) {
			return invalid("a name mark that is no token")
		}
		if m.ETag != nil && (*m.ETag < 1 || *m.ETag > maxETagDigits) {
			return invalid("an ETag of no hex digits or over 64")
		}
		dup := m.ETag != nil && claim("etag"+strconv.Itoa(*m.ETag)) || m.Bare && claim("bare")
		if m.Charset != nil {
			dup = claim("charset"+strconv.FormatBool(*m.Charset)) || dup
		}
		if m.Pragma != nil {
			dup = claim("pragma"+strconv.FormatBool(*m.Pragma)) || dup
		}
		if dup {
			return invalid("a mark that does not tell the controllers apart")
		}
	}
	if names > 1 {
		return invalid("a name mark on more than one controller")
	}
	// A mark on some controllers only is outvoted by the other marks when a vote names the answering controller.
	if n := len(f.Controllers); charsets != 0 && charsets != n || pragmas != 0 && pragmas != n {
		return invalid("a mark that does not tell the controllers apart")
	}
	return nil
}

func (k *KeyRule) check(roles map[string]string, marks map[string]Marks) error {
	if k.Zero() {
		return nil
	}
	if k.Model == (Source{}) || k.Board == (Source{}) {
		return invalid("a key without its model or its board")
	}
	for _, s := range []Source{k.Image.Source, k.Model, k.Board} {
		if s != (Source{}) && !s.placed(roles) {
			return invalid("a key member of no role the family names, or at no pointer")
		}
	}
	for _, m := range []*Source{&k.Model, &k.Board} {
		if m.Pattern == "" {
			continue
		}
		re, err := wholly(m.Pattern)
		if err != nil || slices.ContainsFunc(re.SubexpNames(), func(n string) bool { return n != "" }) {
			return invalid("a key member pattern that is no expression, over 1 KiB or with a group")
		}
		m.re = re
	}
	if k.Image.Pattern != "" || k.Image.Source != (Source{}) {
		if err := k.Image.ready(); err != nil {
			return err
		}
	}
	for id, rule := range k.Relays {
		if _, marked := marks[id]; !marked || id == bmcID {
			return invalid("a relay image of the BMC or of a controller no mark names")
		}
		if !rule.placed(roles) {
			return invalid("a key member of no role the family names, or at no pointer")
		}
		if err := rule.ready(); err != nil {
			return err
		}
		k.Relays[id] = rule
	}
	return nil
}

// placed says whether the source reads a member of a resource a role names.
func (s Source) placed(roles map[string]string) bool {
	_, ok := roles[s.Role]
	return ok && pointer(s.Pointer)
}

// Ready is i compiled as a family's rule is, so that its Cut reads names; it is refused as the family's would be.
func (i ImageSource) Ready() (ImageSource, error) {
	err := i.ready()
	return i, err
}

// ready compiles the image's pattern, which must cut the version, and the line and channel at most, since a set's key
// always names the version.
func (i *ImageSource) ready() error {
	if i.Source == (Source{}) || len(i.Pattern) > maxPattern {
		return invalid("an image pattern with no source, or over 1 KiB")
	}
	re, err := wholly(i.Pattern)
	if err != nil {
		return invalid("an image pattern that is not a regular expression")
	}
	named := map[string]bool{}
	for _, name := range re.SubexpNames() {
		switch name {
		case "":
		case partLine, partChannel, partVersion:
			if named[name] {
				return invalid("an image pattern with a group that is no part of an image key, or one named twice")
			}
			named[name] = true
		default:
			return invalid("an image pattern with a group that is no part of an image key, or one named twice")
		}
	}
	if !named[partVersion] {
		return invalid("an image pattern that names no version")
	}
	i.re = re
	return nil
}

// wholly compiles pattern so that it matches a whole value, whatever alternatives it holds; a pattern of over 1 KiB
// is refused.
func wholly(pattern string) (*regexp.Regexp, error) {
	if len(pattern) > maxPattern {
		return nil, errors.New("too long")
	}
	return regexp.Compile("^(?:" + pattern + ")$")
}
