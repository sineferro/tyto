// SPDX-License-Identifier: BSD-3-Clause

package fixtures

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/version"
	"github.com/sineferro/tyto/internal/wire"
	proxy "github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/testkit"
)

// The paired form's parts, by their path in its output.
const (
	pairCapture = "capture"
	pairTrace   = "trace"
	pairMetrics = "metrics.prom"
)

const (
	traceLabel    = "fixtures"
	traceAgent    = "fixtures-client/1.0"
	tracePassword = "fixtures-password"
	runWait       = 2 * time.Minute // bounds a tool run or a trace in real time, which only a fault holds so long
)

func wireOf(headers [][2]string) []wire.Header {
	out := make([]wire.Header, len(headers))
	for i, h := range headers {
		out[i] = wire.Header{Name: h[0], Value: h[1]}
	}
	return out
}

func headerOf(headers []wire.Header, name string) (string, bool) {
	for _, h := range headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value, true
		}
	}
	return "", false
}

func (b *builder) resource(p string) (record, error) {
	for _, r := range b.resources {
		if r.path == p {
			return r, nil
		}
	}
	return record{}, fmt.Errorf("fixtures: the trace's client reads %s, which the mockup does not hold", p)
}

func jsonText(s string) string {
	q, _ := json.Marshal(s)
	return string(q)
}

// sent is a request the trace's client sends: the headers it carries, and the body.
type sent struct {
	method, path string
	headers      [][2]string
	body         []byte
}

// requests are what the trace's client sends, in order: the service root, a login, then every resource the capture
// read once the proxy has read the account's role, the planted exchanges, and the logout.
func (b *builder) requests(m *bmc, pl *plan, read []string) []sent {
	client := func(token string) [][2]string {
		h := [][2]string{{"Host", b.targetURL().Host}, {"User-Agent", traceAgent}, {"Accept", "application/json"},
			{"OData-Version", "4.0"}}
		if token != "" {
			h = append(h, [2]string{"X-Auth-Token", token})
		}
		return h
	}
	login := []byte(`{"UserName": ` + jsonText(m.account) + `, "Password": "` + tracePassword + `"}`)
	xs := []sent{{method: "GET", path: serviceRoot, headers: client("")},
		{method: "POST", path: sessionsPath, body: login, headers: append(client(""),
			[2]string{"Content-Type", "application/json"}, [2]string{"Content-Length", strconv.Itoa(len(login))})}}
	for _, p := range read {
		xs = append(xs, sent{method: "GET", path: p, headers: client(m.token)})
	}
	for _, e := range pl.exchanges {
		headers := append([][2]string{{"Host", b.targetURL().Host}}, e.Headers...)
		if e.Body != "" {
			headers = append(headers, [2]string{"Content-Length", strconv.Itoa(len(e.Body))})
		}
		xs = append(xs, sent{method: e.Method, path: e.Target, headers: headers, body: []byte(e.Body)})
	}
	return append(xs, sent{method: "DELETE", path: sessionsPath + "/" + m.session, headers: client(m.token)})
}

// crawled is what the client reads: every resource the BMC holds, then the pages the capture's crawl asked for that
// it does not hold, and then the failures the BMC holds.
func (b *builder) crawled(dir string) ([]string, error) {
	d, err := capdir.OpenCapture(dir, capdir.DefaultTotal)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	var read []string
	for _, r := range b.resources {
		read = append(read, r.path)
	}
	for i, r := range d.Requests {
		if _, query, _ := strings.Cut(r.URL, "?"); i > 0 && r.Phase == "crawl" && query != "" && !slices.Contains(read, r.URL) {
			read = append(read, r.URL)
		}
	}
	for _, f := range b.failures {
		read = append(read, f.path)
	}
	return read, nil
}

// roleReadable refuses a tree whose role read cannot be told from the client's own requests: an answer the proxy cuts
// for its size, or that ends the connection, has it dial again, and the lines of that connection would fall among
// the client's, in an order the run does not give.
func (b *builder) roleReadable(account string) error {
	read := func(p string) ([]byte, error) {
		r, err := b.resource(p)
		if err != nil {
			return nil, err
		}
		if len(r.body) > proxy.MaxRoleBody || wire.Closes("HTTP/1.1", wireOf(r.headers)) {
			return nil, fmt.Errorf("fixtures: the role read's answer for %s is over its cap or closes the connection", p)
		}
		if r.status/100 != 2 {
			return nil, nil
		}
		return r.body, nil
	}
	body, err := read(proxy.AccountsPath)
	if err != nil {
		return err
	}
	links, ok := proxy.AccountMembers(bytes.NewReader(body))
	if !ok {
		return nil
	}
	for _, link := range links {
		if body, err = read(link); err != nil {
			return err
		}
		if _, match := proxy.AccountRole(bytes.NewReader(body), account); match {
			return nil
		}
	}
	return nil
}

// traceProxy is the proxy's name and version, as its trace's header gives them.
func traceProxy() string { return "tyto record " + version.String() }

// recordTrace has a client read the BMC the build stands in for through tyto record, which writes the trace into dir.
func (b *builder) recordTrace(pl *plan, dir atrest.Dir, read []string) error {
	if err := b.roleReadable(pl.first(identity.Account, 0, "Administrator")); err != nil {
		return err
	}
	// The proxy stamps its clock beside each exchange, from other goroutines, so a clock that moved would give
	// every run other times: the trace stands at its start.
	clk := clock.NewDriven(b.now)
	m := newBMC(b, pl.first(identity.Session, 0, strings.ToUpper(b.hex(sessionsPath, "Id", 16))),
		pl.first(identity.Account, 0, "Administrator"), clk, func() bool { return false })
	m.exchanges = pl.exchanges
	srv, err := m.start()
	if err != nil {
		return err
	}
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &proxy.Proxy{Listen: testkit.Loopback(), Upstream: &url.URL{Scheme: "https", Host: b.targetURL().Host},
		Label: traceLabel, Clock: clk, Out: dir, InsecureUpstream: true, Intent: proxy.IntentReadOnly,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, srv.Addr())
		}}
	run, err := p.Start(ctx)
	if err != nil {
		return err
	}
	//nolint:gosec // the proxy's own listener, whose certificate the run made
	dialer := &tls.Dialer{NetDialer: &net.Dialer{Timeout: runWait}, Config: &tls.Config{InsecureSkipVerify: true}}
	c, err := dialer.DialContext(ctx, "tcp", run.Addr())
	if err != nil {
		cancel()
		return errors.Join(err, waited(run))
	}
	br := bufio.NewReader(c)
	err = c.SetDeadline(time.Now().Add(runWait))
	for i, x := range b.requests(m, pl, read) {
		if err != nil {
			break
		}
		err = send(c, br, x)
		if err == nil && i == 1 {
			err = roleRead(filepath.Join(dir.Path, trace.File))
		}
	}
	c.Close()
	cancel()
	if err := errors.Join(err, waited(run)); err != nil {
		return err
	}
	return b.restamp(filepath.Join(dir.Path, trace.File), run.Fingerprint())
}

func waited(run *proxy.Run) error {
	if code, err := run.Wait(); code != 0 || err != nil {
		return errors.Join(fmt.Errorf("fixtures: the proxy ended %d", code), err)
	}
	return nil
}

// roleRead waits for the trace to hold the role the proxy read of the account, which it enqueues once its own lines
// are, so that the lines of the client's later requests come after them; the file is the only place the proxy
// shows it, and a wait on the stub's connections ends before the proxy has enqueued it.
func roleRead(file string) error {
	for range runWait / time.Millisecond {
		time.Sleep(time.Millisecond)
		if data, err := os.ReadFile(file); err == nil && bytes.Contains(data, []byte(`{"role":`)) {
			return nil
		}
	}
	return errors.New("fixtures: the proxy wrote no role")
}

// send writes x and reads its answer through.
func send(c net.Conn, br *bufio.Reader, x sent) error {
	req := &wire.Request{Method: x.method, Target: x.path, Proto: "HTTP/1.1", Headers: wireOf(x.headers)}
	if err := wire.WriteRequestHead(c, req); err != nil {
		return err
	}
	if _, err := c.Write(x.body); err != nil {
		return err
	}
	in, err := wire.RelayResponse(br, io.Discard, x.method)
	if err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, in.Body)
	return err
}

// restamp gives the trace its downstream certificate's hash as the seed draws it, in place of the proxy's own, which
// is made new every run.
func (b *builder) restamp(file, fingerprint string) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if !bytes.Contains(data, []byte(fingerprint)) {
		return errors.New("fixtures: the trace holds no downstream certificate hash")
	}
	seeded := []byte(b.hex(pairTrace, "downstream", 64))
	if err := atrest.WriteFile(file+".new", bytes.Replace(data, []byte(fingerprint), seeded, 1)); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

// family is one metric family of the exporter's: the kind of resource its series come from, and its labels,
// each read from a top-level member of the resource, or the first IPv4 address.
type family struct {
	name, help, kind string
	labels           [][2]string
}

var families = []family{
	{"redfish_chassis_info", "Identity of each chassis.", "Chassis",
		[][2]string{{"chassis_id", "Id"}, {"serial_number", "SerialNumber"}}},
	{"redfish_ethernet_interface_info", "Identity of each Ethernet interface.", "EthernetInterface",
		[][2]string{{"interface_id", "Id"}, {"hostname", "HostName"}, {"fqdn", "FQDN"}, {"mac_address", "MACAddress"},
			{"ipv4_address", "IPv4Addresses"}}},
	{"redfish_manager_info", "Identity of each manager.", "Manager",
		[][2]string{{"manager_id", "Id"}, {"uuid", "UUID"}}},
	{"redfish_system_info", "Identity of each computer system.", "ComputerSystem",
		[][2]string{{"system_id", "Id"}, {"hostname", "HostName"}, {"serial_number", "SerialNumber"}, {"uuid", "UUID"}}},
}

// metrics is the exporter's /metrics text for the resources: an info series per resource of each family's kind,
// in path order. A label value the text format would escape is refused, so that each value stands in the file as
// it stands in the resource.
func (b *builder) metrics() ([]byte, []string, error) {
	var text bytes.Buffer
	own := []string{"HELP", "TYPE", "gauge"}
	for _, f := range families {
		own = append(own, f.name, f.help)
		mf := &dto.MetricFamily{Name: &f.name, Help: &f.help, Type: dto.MetricType_GAUGE.Enum()}
		for _, r := range b.resources {
			if r.status != 200 || r.kind[strings.LastIndex(r.kind, ".")+1:] != f.kind {
				continue
			}
			var doc map[string]json.RawMessage
			if json.Unmarshal(r.body, &doc) != nil {
				continue
			}
			m := &dto.Metric{Gauge: &dto.Gauge{Value: new(1.0)}}
			for _, l := range f.labels {
				own = append(own, l[0])
				var v string
				if l[1] == "IPv4Addresses" {
					var addrs []struct{ Address string }
					_ = json.Unmarshal(doc[l[1]], &addrs)
					if len(addrs) > 0 {
						v = addrs[0].Address
					}
				} else {
					_ = json.Unmarshal(doc[l[1]], &v)
				}
				if strings.ContainsAny(v, "\\\"\n") {
					return nil, nil, fmt.Errorf("fixtures: %s holds a %s the metrics would escape", r.path, l[1])
				}
				m.Label = append(m.Label, &dto.LabelPair{Name: new(l[0]), Value: new(v)})
			}
			mf.Metric = append(mf.Metric, m)
		}
		if len(mf.Metric) == 0 {
			continue
		}
		if _, err := expfmt.MetricFamilyToText(&text, mf); err != nil {
			return nil, nil, err
		}
	}
	return text.Bytes(), own, nil
}

// buildTrace writes the paired form to a new directory out: the capture directory, the trace and the metrics.
func buildTrace(b *builder, pl *plan, out, platform string) (Manifest, error) {
	metrics, named, err := b.metrics()
	if err != nil {
		return nil, err
	}
	own := []string{tracePassword, "#Session.v1_9_0.Session", "User Session", traceLabel, traceProxy(), string(proxy.ModeLocal),
		string(proxy.IntentReadOnly), trace.OriginProxy, "none", "session", traceAgent}
	if err := pl.checkUnheld(append(own, named...), "the trace's own text"); err != nil {
		return nil, err
	}
	dir, err := atrest.Open("", out, "fixtures", b.now)
	if err != nil {
		return nil, err
	}
	m, err := b.writePair(dir.Path, pl, platform, metrics)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir.Path))
	}
	return m, nil
}

func (b *builder) writePair(out string, pl *plan, platform string, metrics []byte) (Manifest, error) {
	capture, err := atrest.Open("", filepath.Join(out, pairCapture), "fixtures", b.now)
	if err != nil {
		return nil, err
	}
	if err := b.captureDir(pl, capture, platform, false); err != nil {
		return nil, err
	}
	tr, err := atrest.Open("", filepath.Join(out, pairTrace), "fixtures", b.now)
	if err != nil {
		return nil, err
	}
	read, err := b.crawled(capture.Path)
	if err != nil {
		return nil, err
	}
	if err := b.recordTrace(pl, tr, read); err != nil {
		return nil, err
	}
	if err := atrest.WriteFile(filepath.Join(out, pairMetrics), metrics); err != nil {
		return nil, err
	}
	strs, err := dirStrings(capture.Path)
	if err != nil {
		return nil, err
	}
	for i := range strs {
		strs[i].file = pairCapture + "/" + strs[i].file
	}
	held, err := traceStrings(tr.Path)
	if err != nil {
		return nil, err
	}
	strs = append(append(strs, held...), bodyStrings(metrics, pairMetrics)...)
	return pl.manifest(strs, false)
}

// traceStrings reads the trace back: its lines, then the bodies of each, in the order written.
func traceStrings(dir string) ([]held, error) {
	data, err := os.ReadFile(filepath.Join(dir, trace.File))
	if err != nil {
		return nil, err
	}
	out := jsonLines(data, pairTrace+"/"+trace.File)
	tr, err := trace.Read(bytes.NewReader(data), trace.DefaultLimits)
	if err != nil {
		return nil, err
	}
	for _, l := range tr.Lines {
		for _, body := range []*trace.Body{l.ReqBody, l.RespBody} {
			if body == nil || body.File == "" {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, body.File))
			if err != nil {
				return nil, err
			}
			out = append(out, bodyStrings(data, pairTrace+"/"+body.File)...)
		}
	}
	return out, nil
}
