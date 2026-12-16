// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	jsonv2 "encoding/json/v2"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// The bounds on a SimpleUpdate: the bytes of its body and of the address it names, the redirects a fetch follows, and
// the bytes of response head it reads.
const (
	maxSimple    = 16 << 10
	maxImageURI  = 1 << 10
	maxRedirects = 3
	maxHead      = 32 << 10
)

// fetchSchemes are the URL schemes of the protocols a fetch reads.
var fetchSchemes = map[string]string{"HTTP": "http", "HTTPS": "https"}

// errFetch is an image that could not be fetched, for any reason: it never says which, so that nothing of the server's
// answer or of the address named reaches a client.
var errFetch = errors.New("controller: an image that could not be fetched")

// Fetch is what lets a SimpleUpdate name an image for the controller to fetch, over the protocols it lists, which are
// among HTTP and HTTPS. The fetch asks for the address once and follows at most three redirects, each to a protocol
// listed. It does not check a certificate, as a BMC does not, takes no proxy from the environment and sends nothing of
// the client's: no credentials and no body. It hashes the image as it arrives, under the update's bound, and keeps none
// of it.
type Fetch struct {
	Protocols []string
	// Limit is how long a fetch may take, from its dial to the last byte of the image. It is a wall-time deadline on the
	// connection, as a socket's deadline is, and no logic: the node's clock is not what a server answers by.
	Limit time.Duration
	dial  func(ctx context.Context, network, addr string) (net.Conn, error) // nil dials as net.Dialer does
}

func (f *Fetch) reads(scheme string) bool {
	return slices.ContainsFunc(f.Protocols, func(p string) bool { return fetchSchemes[p] == scheme })
}

// valid says whether the fetch can be run: it has a limit, and protocols that it reads.
func (f *Fetch) valid() bool {
	return f.Limit > 0 && len(f.Protocols) > 0 &&
		!slices.ContainsFunc(f.Protocols, func(p string) bool { _, ok := fetchSchemes[p]; return !ok })
}

// transport is what a fetch is made over: a connection of its own, which takes no proxy.
func (f *Fetch) transport() *http.Transport {
	return &http.Transport{
		DialContext:            f.dial,
		TLSClientConfig:        &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // a BMC does not check the certificate
		TLSHandshakeTimeout:    f.Limit,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: maxHead,
	}
}

// get is the digest of the image at u, or errFetch.
func (f *Fetch) get(ctx context.Context, u *url.URL, max int64) (sum [32]byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, f.Limit)
	defer cancel()
	tr := f.transport()
	// A dial outlives the request that began it, and so would one a server holds in its handshake, unless it is ended.
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects || !f.reads(req.URL.Scheme) {
			return errFetch
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return sum, errFetch
	}
	resp, err := client.Do(req)
	if err != nil {
		return sum, errFetch
	}
	defer resp.Body.Close()
	// A body framed by nothing but the connection's close cannot be told whole from cut short.
	unframed := resp.ContentLength < 0 && len(resp.TransferEncoding) == 0
	if resp.StatusCode != http.StatusOK || resp.ContentLength > max || unframed {
		return sum, errFetch
	}
	// net/http may end a body the deadline cut off as if it were whole, so the deadline is asked after the read as well.
	if sum, err = hashed(resp.Body, max); err != nil || ctx.Err() != nil || sum == sha256.Sum256(nil) {
		return [32]byte{}, errFetch
	}
	return sum, nil
}

// simpleParams are the parameters of a SimpleUpdate that tyto reads. Those a multipart update shares are held to the
// same bounds. The credentials an action may carry are never read, so are never sent.
type simpleParams struct {
	formParams
	ImageURI         string `json:"ImageURI"`
	TransferProtocol string `json:"TransferProtocol"`
}

// simpleRefusal is the verdict that refuses a SimpleUpdate body, the property it refuses, and the value it was given.
type simpleRefusal struct {
	verdict   Verdict
	prop, arg string
}

// simpleRequest is the address that a SimpleUpdate body names, over one of protocols, and the targets it names, or what
// refuses it. The address's scheme must be the protocol's where the body names one, and one of protocols' where it does
// not. It judges the form of the request and never the reach of the address: that is for the fetch.
func simpleRequest(body []byte, protocols []string) (u *url.URL, targets []string, bad *simpleRefusal) {
	var p simpleParams
	if jsonv2.Unmarshal(body, &p) != nil || p.ImageURI == "" || !p.valid() {
		return nil, nil, &simpleRefusal{verdict: Malformed}
	}
	if p.TransferProtocol != "" && !slices.Contains(protocols, p.TransferProtocol) {
		return nil, nil, &simpleRefusal{NotInList, "TransferProtocol", p.TransferProtocol}
	}
	u, ok := imageURL(p.ImageURI)
	if ok && p.TransferProtocol != "" {
		ok = fetchSchemes[p.TransferProtocol] == u.Scheme
	}
	if ok && p.TransferProtocol == "" {
		ok = slices.ContainsFunc(protocols, func(q string) bool { return fetchSchemes[q] == u.Scheme })
	}
	if !ok {
		return nil, nil, &simpleRefusal{FormatError, "ImageURI", withoutLogin(p.ImageURI)}
	}
	return u, p.Targets, nil
}

// imageURL is image as an address with a host and no login, no longer than a client has cause to send, and of no
// character an address may not hold. Its scheme is for the protocol to judge.
func imageURL(image string) (*url.URL, bool) {
	if len(image) > maxImageURI || strings.ContainsFunc(image, Unaddressable) {
		return nil, false
	}
	u, err := url.Parse(image)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return nil, false
	}
	return u, true
}

// withoutLogin is image with any login it holds taken out, so that a refusal never repeats one: all after the scheme's
// "//", or from the start where it has none, up to the last "@". An address may hold an "@" after its host, but a
// login may hold "/", "?" or "#" as typed, so more than a login may go. A "//" that no scheme or nothing precedes is part
// of the login.
func withoutLogin(image string) string {
	at := strings.LastIndex(image, "@")
	if at < 0 {
		return image
	}
	from := 0
	if i := strings.Index(image, "//"); i >= 0 && i < at && (i == 0 || isScheme(image[:i])) {
		from = i + 2
	}
	return image[:from] + image[at+1:]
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
