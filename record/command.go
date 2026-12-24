// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"context"
	"crypto/x509"
	"errors"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/yamlread"
)

// maxFile bounds a file the command reads: rules and certificates are small.
const maxFile = 1 << 20

// Flags are tyto record's, read from the command line and the --config file, but for those of the file alone, those
// that are no setting, and --insecure-upstream, which the command line alone may give.
var Flags = []config.Flag{
	{Name: "upstream", Help: "https://host[:port] of the BMC; required"},
	{Name: "label", Help: "the label of the run, one path element; required"},
	{Name: "intent", Help: "read-only or write; required"},
	{Name: "listen", Default: "127.0.0.1:8443", Help: "the loopback address to listen on"},
	{Name: "out", Help: "the output directory; default captures/raw/<label>-<UTC>/"},
	{Name: "path-rules", Where: config.Config, Help: "a YAML file listing patterns that template a path segment"},
	{Name: "ca", Where: config.Config, Help: "a PEM file of the CAs that verify the upstream"},
	{Name: "insecure-upstream", Where: config.Alone, Kind: config.Bool,
		Help: "take the upstream's first certificate and pin it for the run"},
	{Name: "max-auth-failures", Where: config.Default, Default: strconv.Itoa(DefaultMaxAuthFailures),
		Help: "refused logins after which credentials are no longer forwarded"},
	{Name: "drain", Where: config.Default, Default: DefaultDrain.String(), Help: "how long a stop lets requests in flight run"},
	{Name: "debug", Default: "false", Kind: config.Bool, Help: "write a debug log into the output directory"},
	{Name: "config", Where: config.Alone, Help: "YAML file of flag values"},
}

// Env is what the commands take from their process.
type Env = config.Env

// Main is tyto record, given the flags set, by name. Its error carries the run's exit code (exit.Code).
func Main(ctx context.Context, env Env, set map[string]string) error { return execute(ctx, env, set) }

func execute(ctx context.Context, env Env, set map[string]string) error {
	ctx, cut, abort, stop := signals(ctx)
	defer stop()
	p, err := configure(set)
	if err == nil {
		p.Log, p.Cut, p.Abort = env.Stderr, cut, abort
		var run *Run
		if run, err = p.Start(ctx); err == nil {
			_, err = run.Wait()
		} else {
			// Start writes nothing before the listener binds; an output it made and left empty goes.
			_ = os.Remove(p.Out.Path)
		}
	}
	return err
}

// signals is ctx ended by the first SIGINT or SIGTERM, and channels the second and the third close; stop lets
// them go.
func signals(parent context.Context) (ctx context.Context, second, third <-chan struct{}, stop func()) {
	caught := make(chan os.Signal, 3)
	signal.Notify(caught, os.Interrupt, syscall.SIGTERM)
	ctx, cancel := context.WithCancel(parent)
	again, last, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		for _, end := range []func(){cancel, func() { close(again) }, func() { close(last) }} {
			select {
			case <-caught:
				end()
			case <-done:
				return
			}
		}
	}()
	return ctx, again, last, func() {
		signal.Stop(caught)
		close(done)
		cancel()
	}
}

// configure reads the flags into a proxy, making nothing: every refusal comes before the output exists. Its
// messages never repeat a value, which may be a secret.
func configure(set map[string]string) (*Proxy, error) {
	eff, err := config.Settings(Flags, set, nil)
	if errors.Is(err, config.ErrFile) {
		return nil, exit.Usagef("%v", config.ErrFile)
	}
	if err != nil {
		return nil, err
	}
	str := func(name string) string { return eff[name].Val }
	p := &Proxy{Listen: str("listen"), Label: str("label"), Clock: clock.Real(), Mode: ModeLocal,
		Intent: Intent(str("intent"))}
	if eff["intent"].From == "" {
		return nil, exit.Usagef("--intent is required: read-only or write")
	}
	if p.Intent != IntentReadOnly && p.Intent != IntentWrite {
		return nil, exit.Usagef("--intent is read-only or write")
	}
	if !loopback(p.Listen) {
		return nil, exit.Usagef("--listen is a loopback address with its port")
	}
	if eff["upstream"].From == "" {
		return nil, exit.Usagef("--upstream is required: https://host[:port]")
	}
	if p.Upstream, err = url.Parse(str("upstream")); err != nil || p.Upstream.Scheme != "https" ||
		p.Upstream.Hostname() == "" || p.Upstream.User != nil || p.Upstream.Path != "" || p.Upstream.RawQuery != "" ||
		p.Upstream.Fragment != "" || p.Upstream.Opaque != "" {
		return nil, exit.Usagef("--upstream is https://host[:port]")
	}
	if p.MaxAuthFailures, err = strconv.Atoi(str("max-auth-failures")); err != nil || p.MaxAuthFailures < 1 {
		return nil, exit.Usagef("--max-auth-failures is a count above zero")
	}
	if p.Drain, err = time.ParseDuration(str("drain")); err != nil || p.Drain <= 0 {
		return nil, exit.Usagef("--drain is a duration above zero, with its unit")
	}
	p.InsecureUpstream = config.Setting(Flags, set, "insecure-upstream") == "true"
	if p.Debug, err = strconv.ParseBool(str("debug")); err != nil {
		return nil, exit.Usagef("--debug is a boolean")
	}
	if p.InsecureUpstream && eff["ca"].From != "" {
		return nil, exit.Usagef("the ca key of --config and --insecure-upstream are not taken together")
	}
	if name := eff["path-rules"]; name.From != "" {
		if p.PathRules, err = pathRules(name.Val); err != nil {
			return nil, exit.Usagef("the path-rules key of --config names no file that holds a list of patterns")
		}
		if _, err := NewTemplater(p.PathRules); err != nil {
			return nil, exit.Usagef("the path-rules key of --config holds a pattern that does not compile")
		}
	}
	if name := eff["ca"]; name.From != "" {
		data, err := atrest.ReadFile(name.Val, maxFile)
		p.RootCAs = x509.NewCertPool()
		if err != nil || !p.RootCAs.AppendCertsFromPEM(data) {
			return nil, exit.Usagef("the ca key of --config names no file of certificates")
		}
	}
	if p.Label == "" {
		return nil, exit.Usagef("--label is required")
	}
	if p.Out, err = atrest.Open("", str("out"), p.Label, p.Clock.Now()); err != nil {
		return nil, err
	}
	return p, nil
}

// rulesLimits bound a path rules file.
var rulesLimits = yamlread.Limits{Bytes: maxFile, Files: 1, Total: maxFile, Nodes: 64 << 10, Width: 4 << 10, Depth: 64,
	KeyWork: 2 * (4 << 10) * (4 << 10)}

// pathRules reads a list of patterns; an empty file lists none.
func pathRules(name string) ([]string, error) {
	data, err := atrest.ReadFile(name, maxFile)
	if err != nil {
		return nil, err
	}
	var rules []string
	_, err = yamlread.New(rulesLimits).Parse(data)
	if err == nil {
		err = yamlread.DecodeText(data, &rules)
	}
	if errors.Is(err, yamlread.ErrEmpty) {
		return nil, nil
	}
	return rules, err
}
