// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
)

var errUsage = errors.New("usage")

// request is one call of the driver, as its arguments say: where the login is, the service, how it is logged in to, the
// words of the call, the system it is for by name, as Rufio may give it, and for a media call, the image URL.
type request struct {
	login, addr string
	basic       bool
	verb        []string
	system, url string
}

// maxData bounds a URL and a system name.
const maxData = 2048

// word is an operand of a call: a name, never an option or a path.
var word = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// parse reads the driver's arguments: -login FILE -addr HOST:PORT -auth basic|session [-d JSON], then a call of
// Rufio's: power get, power set STATE, boot set DEVICE [persistent] [efi], or media set KIND. The data may name the
// system, {"system": NAME}, and for media set, the image, {"url": URL}, to insert; media set with no URL ejects. Nothing
// else is read, so that the login and the address come from no operand.
func parse(args []string) (request, error) {
	fs := flag.NewFlagSet("bmclib", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var req request
	var auth, data string
	fs.StringVar(&req.login, "login", "", "")
	fs.StringVar(&req.addr, "addr", "", "")
	fs.StringVar(&auth, "auth", "", "")
	fs.StringVar(&data, "d", "", "")
	if fs.Parse(args) != nil || req.login == "" || (auth != "basic" && auth != "session") {
		return request{}, errUsage
	}
	req.basic = auth == "basic"
	if _, port, err := net.SplitHostPort(req.addr); err != nil || !port16(port) {
		return request{}, errUsage
	}
	req.verb = fs.Args()
	if !slices.ContainsFunc(grammar, func(g call) bool { return g.fits(req.verb) }) {
		return request{}, errUsage
	}
	media := len(req.verb) > 0 && req.verb[0] == "media"
	if data != "" {
		var in struct{ URL, System *string }
		d := json.NewDecoder(bytes.NewReader([]byte(data)))
		d.DisallowUnknownFields()
		if d.Decode(&in) != nil || d.More() || in.URL == nil && in.System == nil ||
			in.URL != nil && (!media || !held(*in.URL)) || in.System != nil && !held(*in.System) {
			return request{}, errUsage
		}
		req.url, req.system = deref(in.URL), deref(in.System)
	}
	return req, nil
}

// held says whether s is a value the data may give: not empty, and within its bound.
func held(s string) bool { return s != "" && len(s) <= maxData }

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func port16(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n > 0 && n < 1<<16 && strconv.Itoa(n) == s
}

// call is the shape of a call: its leading words, then operands of which min to max are free words, and the extra words
// it may end with.
type call struct {
	lead     []string
	min, max int
	extra    []string
}

var grammar = []call{
	{lead: []string{"power", "get"}},
	{lead: []string{"power", "set"}, min: 1, max: 1},
	{lead: []string{"boot", "set"}, min: 1, max: 1, extra: []string{"persistent", "efi"}},
	{lead: []string{"media", "set"}, min: 1, max: 1},
}

func (c call) fits(verb []string) bool {
	if len(verb) < len(c.lead)+c.min || !slices.Equal(verb[:len(c.lead)], c.lead) {
		return false
	}
	rest := verb[len(c.lead):]
	if len(rest) > c.max+len(c.extra) {
		return false
	}
	for i, w := range rest {
		if !word.MatchString(w) {
			return false
		}
		if i >= c.max && (!slices.Contains(c.extra, w) || slices.Contains(rest[c.max:i], w)) {
			return false
		}
	}
	return true
}
