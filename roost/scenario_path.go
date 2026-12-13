// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// PathOK says whether p is a path a scenario may send to: under /redfish, within its length, with no empty segment bar
// one trailing slash (a client sends a read so), fragment, space, backslash or non-ASCII byte, and no segment that is,
// or once decoded holds, a dot, a slash or a backslash. One query may follow the path, as the client writes it, so the
// capture is asked for exactly that one: not empty, of printable ASCII, with no fragment or second question mark.
// The loader checks it with each placeholder stood for by a word, and the engine again after substitution.
func PathOK(p string) bool {
	path, query, asked := strings.Cut(p, "?")
	return len(p) <= maxPathText && pathOK(path, true) && (!asked || queryOK(query))
}

// DefectPathOK says whether p names the answers a capture holds a defect in: a path a machine may hold, and one query at
// most, which names one answer there, with no fragment, space or byte outside ASCII.
func DefectPathOK(p string) bool {
	path, query, asked := strings.Cut(p, "?")
	return pathOK(path, false) && len(p) <= maxPathText && (!asked || queryOK(query))
}

// queryOK says whether q is a query that names one answer: not empty, of printable ASCII, with no fragment or second
// question mark.
func queryOK(q string) bool {
	return q != "" && !strings.ContainsFunc(q, func(r rune) bool { return r <= ' ' || r >= 0x7f || r == '#' || r == '?' })
}

// resourcePathOK is PathOK for a path a machine holds, which never ends in a slash.
func resourcePathOK(p string) bool { return pathOK(p, false) }

func pathOK(p string, slash bool) bool {
	body := p
	if slash {
		body = strings.TrimSuffix(p, "/")
	}
	return len(p) <= maxPathText && pathForm.MatchString(body) &&
		!strings.ContainsFunc(p, func(r rune) bool { return r <= ' ' || r >= 0x7f || r == '\\' }) &&
		!slices.ContainsFunc(strings.Split(p, "/"), badSegment)
}

var encodedSeparator = regexp.MustCompile(`(?i)%(2f|5c|2e)`)

// badSegment says whether a path segment cannot be decoded, is a dot segment once decoded, or hides a separator or a
// dot behind an escape.
func badSegment(seg string) bool {
	u, err := url.PathUnescape(seg)
	return err != nil || u == "." || u == ".." || encodedSeparator.MatchString(seg)
}
