// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"cmp"
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/fetch"
)

// The bounds on a SimpleUpdate: the bytes of its body and of the address it names.
const (
	MaxSimple   = 16 << 10
	maxImageURI = 1 << 10
)

// fetchSchemes are the URL schemes of the protocols a fetch reads.
var fetchSchemes = map[string]string{"HTTP": "http", "HTTPS": "https"}

// errFetch is an image that could not be fetched, for any reason: it never says which, so that nothing of the server's
// answer or of the address named reaches a client.
var errFetch = errors.New("update: an image that could not be fetched")

// Fetch is what lets a SimpleUpdate name an image for the controller to fetch, over the protocols it lists, which are
// among HTTP and HTTPS. The fetch asks for the address once and follows at most three redirects, each to a protocol
// listed and an address that holds no login, which net/http would otherwise send. It does not check a certificate, as a
// BMC does not, takes no proxy from the environment and sends nothing of the client's: no credentials and no body. It
// hashes the image as it arrives, under its own bound or else the update's, and keeps none of it.
type Fetch struct {
	Protocols []string
	// MaxImage is the most bytes of an image that is fetched, the update's own bound where zero.
	MaxImage int64
	// Limit is how long a fetch may take, from its dial to the last byte of the image. It is a wall-time deadline on the
	// connection, as a socket's deadline is, and no logic: the node's clock is not what a server answers by.
	Limit time.Duration
	// Background has the update answered before its image is fetched, and the fetch go on whether its client stays or not.
	Background bool
	dial       func(ctx context.Context, network, addr string) (net.Conn, error) // nil dials as net.Dialer does
}

// valid says whether the fetch can be run: it has a limit, no bound below zero, and protocols that it reads.
func (f *Fetch) valid() bool {
	return f.Limit > 0 && f.MaxImage >= 0 && len(f.Protocols) > 0 &&
		!slices.ContainsFunc(f.Protocols, func(p string) bool { _, ok := fetchSchemes[p]; return !ok })
}

// Get is the digest of the image at u, read for sizes, or errFetch. The image is held to max where the fetch has no bound.
func (f *Fetch) Get(ctx context.Context, u *url.URL, max int64, sizes []int64) (Digest, error) {
	schemes := make([]string, 0, len(f.Protocols))
	for _, p := range f.Protocols {
		schemes = append(schemes, fetchSchemes[p])
	}
	d := digesting(sizes)
	get := fetch.Fetch{Schemes: schemes, Max: cmp.Or(f.MaxImage, max), Total: f.Limit, Dial: f.dial}
	if _, err := get.Get(ctx, u, d); err != nil {
		return Digest{}, errFetch
	}
	return d.digest(), nil
}

// simpleParams are the parameters of a SimpleUpdate that tyto reads. Those a multipart update shares are held to the
// same bounds. The credentials an action may carry are never read, so are never sent.
type simpleParams struct {
	formParams
	ImageURI         string `json:"ImageURI"`
	TransferProtocol string `json:"TransferProtocol"`
}

// SimpleFault is what is wrong with a SimpleUpdate body.
type SimpleFault int

// The faults: a body that is not the action's, a property whose value is none of those there are, and one of another form.
const (
	NotSimple SimpleFault = iota
	NotListed
	NotAddress
)

// SimpleRefusal is why a SimpleUpdate body is refused, and but for NotSimple the property at fault and the value it was given.
type SimpleRefusal struct {
	Fault           SimpleFault
	Property, Value string
}

// SimpleRequest is the address that a SimpleUpdate body names, over one of protocols, and the targets it names, or what
// refuses it. An address with no scheme has that of the protocol the body names; one with a scheme keeps it whatever
// protocol of protocols is named, as the DMTF has a service ignore the parameter there. Either way the scheme must be one
// of protocols'. A refusal repeats the address as it was sent, but for a login and a query. It judges the form of the request and
// never the reach of the address: that is for the fetch.
func SimpleRequest(body []byte, protocols []string) (u *url.URL, targets []string, bad *SimpleRefusal) {
	var p simpleParams
	if jsonv2.Unmarshal(body, &p) != nil || p.ImageURI == "" || !p.valid() {
		return nil, nil, &SimpleRefusal{Fault: NotSimple}
	}
	if p.TransferProtocol != "" && !slices.Contains(protocols, p.TransferProtocol) {
		return nil, nil, &SimpleRefusal{NotListed, "TransferProtocol", p.TransferProtocol}
	}
	image := p.ImageURI
	if p.TransferProtocol != "" && !hasScheme(image) {
		image = fetchSchemes[p.TransferProtocol] + "://" + strings.TrimPrefix(image, "//")
	}
	u, ok := imageURL(image)
	ok = ok && len(p.ImageURI) <= maxImageURI &&
		slices.ContainsFunc(protocols, func(q string) bool { return fetchSchemes[q] == u.Scheme })
	if !ok {
		return nil, nil, &SimpleRefusal{NotAddress, "ImageURI", ShownAddress(p.ImageURI)}
	}
	return u, p.Targets, nil
}

// hasScheme says whether image begins with a URL scheme. A name before a digit is a host and its port, though a URL's
// grammar reads it as a scheme.
func hasScheme(image string) bool {
	colon := strings.Index(image, ":") + 1
	port := colon < len(image) && image[colon] >= '0' && image[colon] <= '9'
	return isScheme(image[:colon]) && !port
}

// imageURL is image as an address with a host and no login, and of no character an address may not hold. Its length and
// its scheme are for the caller to judge.
func imageURL(image string) (*url.URL, bool) {
	if strings.ContainsFunc(image, Unaddressable) {
		return nil, false
	}
	u, err := url.Parse(image)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return nil, false
	}
	return u, true
}

// ShownAddress is image as a refusal repeats it. It has no login: all after the scheme's "//", or from the start where it has
// none, up to the last "@". An address may hold an "@" after its host, but a login may hold a "/" as typed, so more than a login
// may go. A "//" that no scheme or nothing precedes is part of the login. Nor has it a query or a fragment, where a signature or
// a token may be. Where a "?" or a "#" comes before that "@", which may be of a login or of a query, no more than the scheme is
// left.
func ShownAddress(image string) string {
	at, query := strings.LastIndex(image, "@"), strings.IndexAny(image, "?#")
	if at < 0 {
		if query >= 0 {
			image = image[:query]
		}
		return image
	}
	from := 0
	if i := strings.Index(image, "//"); i >= 0 && i < at && (i == 0 || isScheme(image[:i])) {
		from = i + 2
	}
	if query >= 0 && query < at {
		return image[:from]
	}
	return image[:from] + ShownAddress(image[at+1:])
}

// isScheme says whether s is a URL scheme and its colon.
func isScheme(s string) bool {
	name, ok := strings.CutSuffix(s, ":")
	if !ok || name == "" {
		return false
	}
	for i, r := range name {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		inner := r >= '0' && r <= '9' || r == '+' || r == '-' || r == '.'
		if !letter && (i == 0 || !inner) {
			return false
		}
	}
	return true
}

// Unaddressable says whether r is a character no address a controller reads may hold: a blank, a C0 or C1 control,
// a bidirectional formatting character, or the stand-in for a byte that is no UTF-8.
func Unaddressable(r rune) bool {
	return r <= ' ' || r >= 0x7f && r <= 0x9f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 ||
		r == utf8.RuneError
}
