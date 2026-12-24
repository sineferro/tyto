// SPDX-License-Identifier: BSD-3-Clause

package fixtures

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// captureLimits are the settings tyto capture runs with when none is given, but for no retries and runtime and
// unhealthy-time caps of a day, which the host-off form's 503 answers would otherwise stop the run at.
func captureLimits(pass2Changes int) capture.Limits {
	l := capture.DefaultLimits()
	l.Retries, l.MaxRuntime, l.MaxUnhealthy, l.Pass2Changes = 0, 24*time.Hour, 24*time.Hour, pass2Changes
	return l
}

// captureDir writes the capture directory of the build into dir: what tyto capture writes when it reads the BMC the
// build stands in for, with the plant's note and certificate facts put in and the directory stamped as the
// fixture it is. It logs in as the session the plant names, or one the BMC issues; the probes and the second pass
// are those of the form.
func (b *builder) captureDir(pl *plan, dir atrest.Dir, platform string, passes bool) error {
	clk := &idling{Driven: clock.NewDriven(b.now)}
	m := newBMC(b, cmp.Or(pl.login, strings.ToUpper(b.hex(sessionsPath, "Id", 16))), "Administrator", clk.Driven,
		clk.long.Load)
	srv, err := m.start()
	if err != nil {
		return err
	}
	defer srv.Close()
	run := &capture.Run{
		Target: b.targetURL(), Auth: capture.Auth{User: m.account, Password: tracePassword},
		Limits: captureLimits(b.pass2Changes), Clock: clk, Out: capture.Dir(dir), Platform: platform, Role: "bmc", Probes: passes,
		Dial: m.dial, Resolver: m.resolver(), Insecure: true,
	}
	if passes {
		run.Pass2 = capture.Pass2All
	}
	ctx, cancel := context.WithTimeout(context.Background(), runWait)
	defer cancel()
	sum, err := run.Do(ctx)
	if err != nil || sum.Stop != "complete" || sum.Exit != 0 {
		return errors.Join(fmt.Errorf("fixtures: the capture stopped %q with exit %d", sum.Stop, sum.Exit), err)
	}
	if err := b.timingsHeld(pl, dir.Path); err != nil {
		return err
	}
	return b.stamp(dir.Path)
}

// stamp makes the capture directory the fixture's: its marker and tool are the fixtures', and capture.json
// carries the plant's target, note and certificate facts.
func (b *builder) stamp(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	c, err := capdir.ReadCapture(root)
	if err != nil {
		return err
	}
	c.Tool, c.Note, c.Family = marker.Fixtures.Name(), b.capture.Note, b.capture.Family
	if b.capture.TLS != (capdir.TLSFacts{}) {
		c.TLS.LeafSHA256, c.TLS.Subject, c.TLS.Issuer = b.capture.TLS.LeafSHA256, b.capture.TLS.Subject, b.capture.TLS.Issuer
	}
	line, err := json.Marshal(c, json.Deterministic(true))
	if err != nil {
		return err
	}
	if err := replaced(root, "capture.json", append(line, '\n')); err != nil {
		return err
	}
	if err := root.Remove(marker.Name); err != nil {
		return err
	}
	return marker.CreateAt(filepath.Join(dir, marker.Name), marker.Fixtures, capdir.Format, b.now)
}

// replaced writes data over the file name of root.
func replaced(root *os.Root, name string, data []byte) error {
	temp := "." + name + ".tmp"
	if err := root.WriteFile(temp, data, 0o600); err != nil {
		return err
	}
	return root.Rename(temp, name)
}

// targetURL is the BMC's address as the plant gives it: a URL, or an authority for https.
func (b *builder) targetURL() *url.URL {
	if u, err := url.Parse(b.capture.Target); err == nil && u.Host != "" {
		return u
	}
	return &url.URL{Scheme: "https", Host: b.capture.Target}
}

// timingsHeld refuses a plant a timing the capture wrote is in, which no notation of it could be told from.
func (b *builder) timingsHeld(pl *plan, dir string) error {
	d, err := capdir.OpenCapture(dir, capdir.DefaultTotal)
	if err != nil {
		return err
	}
	defer d.Close()
	var texts []string
	for _, r := range d.Requests {
		for _, n := range []int{r.Timing.DNS, r.Timing.Connect, r.Timing.TLS, r.Timing.TTFB, r.Timing.Total} {
			texts = append(texts, strconv.Itoa(n))
		}
	}
	return pl.checkUnheld(texts, "the capture's timings")
}
