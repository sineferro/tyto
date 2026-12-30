// SPDX-License-Identifier: BSD-3-Clause

// Package fetch reads an image from an HTTP or HTTPS address into a writer, under bounds that hold whatever the server does.
//
// A fetch asks for the address once, with a GET that carries nothing of the client's: no login, no cookie, no body. It takes no
// proxy from the environment, checks no certificate, and follows at most three redirects, each to an address that holds no login
// and whose scheme is one the fetch serves. An answer is an image only if its status is 200, its body is framed by a length or by
// chunks, and it holds at least a byte and at most Max.
//
// Time is the Clock's, so that a test drives it: a fetch that has received no byte for Idle, or that is still going after Total,
// has stalled. What a fetch fails with is one of the package's errors, in fixed words that quote neither the address nor
// the server's answer. A fetch ended by its context fails with the context's error.
package fetch

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
)

var (
	// ErrScheme is an address whose scheme the fetch does not serve, as given or as a redirect gave it.
	ErrScheme = errors.New("fetch: scheme not served")
	// ErrAddress is an address that is refused, as one is that holds a login or names no host, or that no server answers.
	ErrAddress = errors.New("fetch: address refused or not answered")
	// ErrAnswer is an answer that is no image: a status, a framing, a redirect chain or a body that is wrong or cut short.
	ErrAnswer = errors.New("fetch: bad answer")
	// ErrEmpty is the ErrAnswer of an answer that is whole and holds no byte.
	ErrEmpty = fmt.Errorf("%w: empty", ErrAnswer)
	// ErrStalled is a fetch that was idle for too long, or went on for too long.
	ErrStalled = errors.New("fetch: stalled")
	// ErrTooLarge is an image of more than Max bytes.
	ErrTooLarge = errors.New("fetch: too large")
	// ErrWrite is a writer that failed.
	ErrWrite = errors.New("fetch: could not be written")
)

const (
	maxRedirects = 3
	maxHead      = 32 << 10
	chunk        = 32 << 10
)

// Fetch is what reads an image. A zero Total or Idle is no bound of that kind.
type Fetch struct {
	// Schemes are those the fetch serves: "http" and "https".
	Schemes []string
	// Max is the most bytes an image may hold.
	Max int64
	// Total is how long a fetch may take, from its dial to the last byte, and Idle how long it may go without a byte, the wait
	// for the answer's head included. Both are the Clock's time, but for the handshake, which the transport times by the wall.
	Total, Idle time.Duration
	// Clock is the time of both; nil is the wall's.
	Clock clock.Clock
	// Dial opens a connection; nil dials as net.Dialer does.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

func (f *Fetch) serves(scheme string) bool { return slices.Contains(f.Schemes, scheme) }

// transport is what a fetch is made over: a connection of its own, which takes no proxy.
func (f *Fetch) transport() *http.Transport {
	return &http.Transport{
		DialContext:            f.Dial,
		TLSClientConfig:        &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the image's server is not vouched for
		TLSHandshakeTimeout:    f.Total,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: maxHead,
	}
}

// watch is the two bounds of a fetch, which end it by cancelling its context.
type watch struct {
	clk    clock.Clock
	idle   time.Duration
	cancel context.CancelCauseFunc
	mu     sync.Mutex
	last   time.Time
	timers []clock.Timer
	over   bool
}

func (w *watch) saw() {
	w.mu.Lock()
	w.last = w.clk.Now()
	w.mu.Unlock()
}

// arm has the idle bound looked at once it has passed since the last byte seen: one that came meanwhile moves it on, so that
// a long fetch arms one timer for each bound and not one for each read.
func (w *watch) arm() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.over {
		w.timers = append(w.timers, w.clk.AfterFuncAt(w.last.Add(w.idle), w.look))
	}
}

func (w *watch) look() {
	w.mu.Lock()
	left := w.idle - w.clk.Now().Sub(w.last)
	w.mu.Unlock()
	if left > 0 {
		w.arm()
		return
	}
	w.cancel(ErrStalled)
}

func (w *watch) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.over = true
	for _, t := range w.timers {
		t.Stop()
	}
}

// seen is a body whose every read counts as progress.
type seen struct {
	io.Reader
	w *watch
}

func (s seen) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	if n > 0 {
		s.w.saw()
	}
	return n, err
}

// sink is a writer that notes the first error it gives.
type sink struct {
	w   io.Writer
	err error
}

func (s *sink) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if err != nil && s.err == nil {
		s.err = err
	}
	return n, err
}

// Get writes the image at u to w and says how many bytes it held, or fails with one of the package's errors, or the context's.
// What w holds after a failure is no image.
func (f *Fetch) Get(ctx context.Context, u *url.URL, w io.Writer) (int64, error) {
	if !f.serves(u.Scheme) {
		return 0, ErrScheme
	}
	if u.Hostname() == "" || u.User != nil {
		return 0, ErrAddress
	}
	clk := f.Clock
	if clk == nil {
		clk = clock.Real()
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	wt := &watch{clk: clk, idle: f.Idle, cancel: cancel, last: clk.Now()}
	defer wt.stop()
	if f.Total > 0 {
		wt.timers = append(wt.timers, clk.AfterFunc(f.Total, func() { cancel(ErrStalled) }))
	}
	if f.Idle > 0 {
		wt.arm()
	}
	n, err := f.get(ctx, wt, u, w)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		return 0, err
	}
	return n, nil
}

func (f *Fetch) get(ctx context.Context, wt *watch, u *url.URL, w io.Writer) (int64, error) {
	tr := f.transport()
	// A dial outlives the request that began it, and so would one a server holds in its handshake, unless it is ended.
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		switch {
		case len(via) > maxRedirects:
			return ErrAnswer
		case !f.serves(req.URL.Scheme):
			return ErrScheme
		case req.URL.User != nil || req.URL.Hostname() == "":
			return ErrAddress
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, ErrAddress
	}
	resp, err := client.Do(req)
	if err != nil {
		for _, known := range []error{ErrScheme, ErrAddress, ErrAnswer} {
			if errors.Is(err, known) {
				return 0, known
			}
		}
		return 0, ErrAddress
	}
	defer resp.Body.Close()
	wt.saw()
	// A body framed by nothing but the connection's close cannot be told whole from cut short.
	unframed := resp.ContentLength < 0 && len(resp.TransferEncoding) == 0
	switch {
	case resp.StatusCode != http.StatusOK || unframed:
		return 0, ErrAnswer
	case resp.ContentLength > f.Max:
		return 0, ErrTooLarge
	}
	out := &sink{w: w}
	n, err := io.CopyBuffer(out, io.LimitReader(seen{resp.Body, wt}, f.Max+1), make([]byte, chunk))
	switch {
	case out.err != nil:
		return 0, ErrWrite
	case err != nil:
		return 0, ErrAnswer
	case n > f.Max:
		return 0, ErrTooLarge
	case ctx.Err() != nil: // net/http may end a body that the cancellation cut off as if it were whole
		return 0, context.Cause(ctx)
	case n == 0:
		return 0, ErrEmpty
	}
	return n, nil
}
