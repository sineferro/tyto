// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/identity/facts"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/version"
)

const (
	mapFileName = "identity-map.jsonl"
	// maxMap bounds the bytes of an identity map read.
	maxMap = 64 << 20
)

// mapHeader is the first line of an identity map.
type mapHeader struct {
	IdentityMap int    `json:"identityMap"`
	KeyID       string `json:"keyId"`
	Sanitizer   string `json:"sanitizer"`
	Created     string `json:"created"`
}

// mapLine is one original with its pseudonym and what the pseudonym was drawn from: whether the original is a
// word, which is replaced only where it is classed.
type mapLine struct {
	Class     string `json:"class"`
	Original  string `json:"original"`
	Pseudonym string `json:"pseudonym"`
	Shaped    bool   `json:"shaped,omitzero"`
	Prefix    string `json:"prefix,omitzero"`
	Domain    bool   `json:"domain,omitzero"`
	Number    bool   `json:"number,omitzero"`
	Word      bool   `json:"word,omitzero"`
	Shape     string `json:"shape,omitzero"`
}

// keyID names a key without showing it.
func keyID(key []byte) string {
	h := hmac.New(sha256.New, key)
	h.Write([]byte("tyto-key-id"))
	return hex.EncodeToString(h.Sum(nil))
}

// carriedClass says whether a map line's class text names a class a map holds.
func carriedClass(text string) bool {
	c, err := identity.Parse(text)
	return err == nil && facts.Carried(c)
}

func (l mapLine) original() identity.Original {
	return identity.Original{Class: identity.Class(l.Class), Value: l.Original, Prefix: l.Prefix, Domain: l.Domain,
		Number: l.Number, Shaped: l.Shaped, Image: l.Shape == "image"}
}

// readMap reads the identity map in dir, made with key: its header has the one version and this key's id, and
// each line one original of a class a map holds.
func readMap(dir string, key []byte) ([]mapLine, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errInput
	}
	defer root.Close()
	data, err := readRegular(root, mapFileName, maxMap)
	if err != nil {
		return nil, err
	}
	head, rest, _ := bytes.Cut(data, []byte("\n"))
	var h mapHeader
	if json.Unmarshal(head, &h, json.RejectUnknownMembers(true)) != nil || h.IdentityMap != 1 || h.KeyID == "" ||
		h.KeyID != keyID(key) {
		return nil, errInput
	}
	var out []mapLine
	for line := range bytes.SplitSeq(rest, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var l mapLine
		if json.Unmarshal(line, &l, json.RejectUnknownMembers(true)) != nil || l.Original == "" || l.Pseudonym == "" ||
			!carriedClass(l.Class) || len(out) >= maxValues || l.Number && !numberLine(l) {
			return nil, errInput
		}
		out = append(out, l)
	}
	return out, nil
}

// numberLine says whether a number's line is one a collection makes: a serial written as a number, its pseudonym a
// number too, with nothing drawn around it.
func numberLine(l mapLine) bool {
	return l.Class == string(identity.Serial) && number.MatchString(l.Original) && number.MatchString(l.Pseudonym) &&
		l.Prefix == "" && !l.Shaped && !l.Domain
}

// makeMapDir makes the directory an identity map is written in, at rest and marked.
func makeMapDir(path string, now time.Time) (string, error) {
	dir, err := atrest.Open("", path, "map", now)
	if err != nil {
		return "", err
	}
	if err := marker.Create(dir.Path, marker.Sanitize, capdir.Format, now); err != nil {
		os.RemoveAll(dir.Path)
		return "", err
	}
	return dir.Path, nil
}

// writeMap writes the identity map of a run into dir: one line for each class and original, in collection order.
func writeMap(dir string, key []byte, list []identity.Original, p *plan, now time.Time) error {
	head, err := json.Marshal(mapHeader{1, keyID(key), version.String(), now.UTC().Format(time.RFC3339)})
	if err != nil {
		return err
	}
	out := slices.Concat(head, []byte("\n"))
	done := map[string]bool{}
	for i, o := range list {
		k := string(o.Class) + "\x00" + o.Class.Canon(o.Value)
		l, ok := lineOf(o, i, p)
		if !ok || done[k] {
			continue
		}
		done[k] = true
		line, err := json.Marshal(l)
		if err != nil {
			return err
		}
		out = append(append(out, line...), '\n')
	}
	return atrest.WriteFile(filepath.Join(dir, mapFileName), out)
}

// lineOf is the map line of collected original i, and whether a map holds one for it.
func lineOf(o identity.Original, i int, p *plan) (mapLine, bool) {
	if !facts.Carried(o.Class) || p.drawn[i] == o.Value || !utf8.ValidString(o.Value) {
		return mapLine{}, false
	}
	_, word := p.words[o]
	shape := ""
	if o.Image {
		shape = "image"
	}
	return mapLine{string(o.Class), o.Value, p.drawn[i], o.Shaped, o.Prefix, o.Domain, o.Number, word, shape}, true
}

// sameDraw says whether this run drew each carried original, at its place in list, as its map says; a map made
// with other options, other rules or by hand draws otherwise. A carried original this run found to be a secret has
// no place, and is no identifier to draw.
func sameDraw(carried []mapLine, at []int, list []identity.Original, p *plan) bool {
	for k, l := range carried {
		if at[k] < 0 {
			continue
		}
		if got, ok := lineOf(list[at[k]], at[k], p); !ok || got != l {
			return false
		}
	}
	return true
}
