// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/logx"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/roost"
	"github.com/sineferro/tyto/sanitize"
)

var pass2Modes = map[string]Pass2{"default": Pass2Default, "all": Pass2All, "none": Pass2None}

// redacted names what a log line may never carry: the credential and challenge headers and the password.
var redacted = credential.Logged

// ExitUnsanitized is the exit of a run whose capture is complete but whose sanitizing did not finish.
const ExitUnsanitized exit.Kind = 13

// processOrder ranks the conditions a run that sanitizes can end with, most severe first: a session left on the BMC
// before an output that stays marked or is taken away, which leaves nothing unsafe.
var processOrder = append(slices.Clone(precedence), ExitUnsanitized, exit.Findings)

// Exits are the exit codes of tyto capture, as its help lists them.
var Exits = []exit.Row{
	{Kind: exit.OK, Words: "complete and sanitized clean; the session deleted"},
	{Kind: exit.Findings, Words: "complete, but the sanitized output has residual findings: it stays marked, see the report"},
	{Kind: exit.Usage, Words: "usage or configuration error; nothing sent"},
	{Kind: exit.Unreachable,
		Words: "target unreachable, a login answered with no 2xx, 401 or 403, or its leaf certificate not pinned or not trusted"},
	{Kind: exit.Policy, Words: "refused by policy: the safety guard tripped, a bug; or a --roost that is no roost"},
	{Kind: exit.Internal, Words: "internal error"},
	{Kind: capdir.ExitPartial,
		Words: "partial, not sanitized: stopped by the load contract, a request, runtime, log, body or line cap, a signal, " +
			"or a write error"},
	{Kind: capdir.ExitAuth,
		Words: "authentication failed: the login answered 401 or 403, or a resource read before came to answer 401"},
	{Kind: capdir.ExitLogout, Words: "complete, but the logout failed: a session may be left on the BMC"},
	{Kind: ExitUnsanitized, Words: "complete, but sanitizing did not finish: the raw capture is kept; run tyto capture sanitize"},
}

// Env is what a run takes from its process: the terminal the credentials are asked on, standard input and error
// both, the log, standard error, and the sanitize phase's words, standard output.
type Env struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// Getenv reads the environment; nil reads none.
	Getenv func(string) (string, bool)
}

// Main is tyto capture, given the flags set, by name. Its error carries the run's exit code (exit.Code).
func Main(ctx context.Context, env Env, set map[string]string) error { return execute(ctx, env, set) }

func logger(env Env) *slog.Logger {
	return logx.New(env.Stderr, clock.Real(), "capture", "local", "capture", redacted)
}

func execute(ctx context.Context, env Env, set map[string]string) error {
	ctx, abandon, stop := signals(ctx)
	defer stop()
	log := logger(env)
	run, plan, err := configure(ctx, env, set, log)
	if err != nil {
		return err
	}
	run.Abandon, run.Log, run.Hold = abandon, log, plan != nil
	log.Info("run started", "target", run.Target.String(), "platform", run.Platform, "out", run.Out.Path)
	sum, err := run.Do(ctx)
	if sum.Held != nil {
		defer sum.Held.Close()
	}
	if err == nil {
		level, attrs := slog.LevelInfo, []any{"stop", sum.Stop, "exit", sum.Exit}
		if sum.Stop != capdir.StopComplete {
			level = slog.LevelError
		}
		if sum.Leaf != "" {
			attrs = append(attrs, "leafSha256", sum.Leaf)
		}
		log.Log(ctx, level, "run ended", attrs...)
	}
	if sum.Stop == capdir.StopWriteError || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		log.Error("the output could not be written", "hint",
			"see that its disk has room, then resume the capture, or start again if it made no request")
	}
	if sum.Logout != nil {
		log.Error("logout failed", "error", sum.Logout.Error(), "hint",
			"the session may need deleting by hand: the capture's request log names it")
	}
	if err != nil && exit.Code(err) == int(exit.Usage) {
		return err
	}
	if err != nil {
		return &exit.Error{Kind: exit.Internal, Err: err}
	}
	phase := exit.OK
	switch {
	case sum.Removed:
		log.Error("nothing was kept: the certificate was refused at first contact")
	case plan == nil:
	case sum.Stop != capdir.StopComplete && sum.Ended:
		log.Error("not sanitized: the capture ended unfinished, and cannot be resumed", "stop", sum.Stop)
	case sum.Stop != capdir.StopComplete:
		log.Error("not sanitized: the capture is partial", "hint", "resume it, and it is sanitized once complete")
	default:
		phase = sanitized(ctx, plan, run.Out.Path, log)
	}
	switch k := exit.Resolve(processOrder, exit.Kind(sum.Exit), phase); k {
	case exit.OK:
		return nil
	case exit.Kind(sum.Exit):
		return &exit.Error{Kind: k, Err: fmt.Errorf("stopped: %s", sum.Stop)}
	case exit.Findings:
		return &exit.Error{Kind: k, Err: errors.New("the sanitized output has residual findings: see the report")}
	case ExitUnsanitized:
		return &exit.Error{Kind: k, Err: errors.New("sanitizing did not finish: the raw capture is kept")}
	default:
		return &exit.Error{Kind: k}
	}
}

// sanitized is the sanitize phase of a complete capture at raw, which the run still holds, and the exit it ends with.
// A failure the operator can fix leaves the raw capture to sanitize again.
func sanitized(ctx context.Context, plan *sanitize.Plan, raw string, log *slog.Logger) exit.Kind {
	phaseHook()
	err := plan.Run(ctx, raw, true)
	switch k := exit.Kind(exit.Code(err)); k {
	case exit.OK:
		log.Info("sanitized")
		return k
	case exit.Findings:
		log.Warn("sanitized with residual findings: the output stays marked", "hint", "see the report")
		return k
	case exit.Internal:
		log.Error("not sanitized: an internal error", "hint", "the raw capture is kept: run tyto capture sanitize on it")
		return k
	default:
		log.Error("not sanitized", "error", err.Error(), "hint", "the raw capture is kept: run tyto capture sanitize on it")
		return ExitUnsanitized
	}
}

// signals is ctx ended by the first SIGINT or SIGTERM, and a channel the second closes; stop lets
// both go.
func signals(parent context.Context) (ctx context.Context, second <-chan struct{}, stop func()) {
	caught := make(chan os.Signal, 2)
	signal.Notify(caught, os.Interrupt, syscall.SIGTERM)
	ctx, cancel := context.WithCancel(parent)
	again, done := make(chan struct{}), make(chan struct{})
	go func() {
		for _, end := range []func(){cancel, func() { close(again) }} {
			select {
			case <-caught:
				end()
			case <-done:
				return
			}
		}
	}()
	return ctx, again, func() {
		signal.Stop(caught)
		close(done)
		cancel()
	}
}

// configure resolves and validates the settings, settles the sanitize phase unless --raw is given, asks for
// credentials, and makes the output directory last, so a usage error leaves nothing behind; only then does it dump the
// settings, so a refused value is never shown.
func configure(ctx context.Context, env Env, set map[string]string, log *slog.Logger) (*Run, *sanitize.Plan, error) {
	eff, err := config.Settings(Flags, set, env.Getenv)
	if err != nil {
		return nil, nil, err
	}
	table, err := families(eff["roost"])
	if err != nil {
		return nil, nil, err
	}
	rawSet, err := alone(set, "raw")
	if err != nil {
		return nil, nil, err
	}
	raw := rawSet.Val == "true"
	insecure, err := alone(set, "insecure")
	if err != nil {
		return nil, nil, err
	}
	roots, err := trusted(eff, insecure.Val == "true")
	if err != nil {
		return nil, nil, err
	}
	if dir, ok := set["resume"]; ok {
		run, plan, err := resumed(ctx, env, log, eff, table, dir, rawSet, insecure)
		if err == nil {
			run.Insecure, run.RootCAs = insecure.Val == "true", roots
		}
		return run, plan, err
	}
	run, err := settled(eff, table)
	if err != nil {
		return nil, nil, err
	}
	run.Insecure, run.RootCAs = insecure.Val == "true", roots
	// The raw capture is kept in the roost unless --raw names where it goes: nothing defaults into the working
	// directory.
	out := eff["out"].Val
	switch {
	case !raw && eff["roost"].Val == "":
		return nil, nil, exit.Usagef("--roost is required unless --raw: the raw capture is kept in the roost")
	case raw && eff["roost"].Val == "" && out == "":
		return nil, nil, exit.Usagef("--out or --roost is required: the capture goes into a roost by default")
	case !raw:
		out = ""
	}
	plan, err := sanitizing(env, eff, raw, table.Rules[run.FamilyName].Sanitizer)
	if err != nil {
		return nil, nil, err
	}
	stdin, _ := env.Stdin.(*os.File)
	stderr, _ := env.Stderr.(*os.File)
	if run.Auth.User, run.Auth.Password, err = Credentials(ctx, eff["user"], eff["password"], stdin, stderr); err != nil {
		return nil, nil, err
	}
	run.Out, err = atrest.Open(eff["roost"].Val, out, run.Platform, run.Clock.Now())
	if errors.Is(err, atrest.ErrExists) && out != "" && capdir.Unbegun(out) {
		run.Out, err = atrest.Retake(out)
	}
	if err != nil {
		return nil, nil, err
	}
	log.Info("config", "settings", dump(eff, "", rawSet, insecure))
	if plan != nil && eff["key"].Val == "" {
		log.Info(sanitize.OwnKey)
	}
	return run, plan, nil
}

// sanitizing settles the sanitize phase of a run that is not --raw, with the rule files its family names and then the
// ones --rules names. A run that is --raw takes no sanitize setting from its command line, which would read as a run that
// sanitizes; one from the environment or the file it ignores, so a standing key does not make --raw unusable.
func sanitizing(env Env, eff config.Effective, raw bool, family []string) (*sanitize.Plan, error) {
	if raw {
		for _, name := range []string{"key", "rules"} {
			if eff[name].From == "flag" {
				return nil, exit.Usagef("--%s cannot be given with --raw: the run sanitizes nothing", name)
			}
		}
		return nil, nil
	}
	named := family
	if v := eff["rules"].Val; v != "" {
		named = append(slices.Clone(family), v)
	}
	return sanitize.Prepare(env.Stdout, env.Stderr, sanitize.Settings{Key: eff["key"].Val, Rules: strings.Join(named, ","),
		Denylist: eff["denylist"].Val, Waivers: eff["waivers"].Val, Out: eff["out"].Val, Roost: eff["roost"].Val})
}

// settled is a first run as the settings say, checked, but for its credentials and its output.
func settled(eff config.Effective, table profile.Table) (*Run, error) {
	for _, rw := range settings {
		if rw.required && eff[rw.Name].Val == "" {
			return nil, exit.Usagef("--%s is required", rw.Name)
		}
	}
	run := &Run{Clock: clockHook(clock.Real()), Dial: dialHook((&net.Dialer{}).DialContext), Resolver: net.DefaultResolver}
	if err := run.load(eff, false); err != nil {
		return nil, err
	}
	if err := run.named(table, run.FamilyName); err != nil {
		return nil, err
	}
	return run, nil
}

// families are tyto's baselines and the families of the roost the setting names, if any: one not
// there is a usage error, and one that is not a roost is refused.
func families(v config.Value) (profile.Table, error) {
	t, err := roost.FamilyTable(v.Val)
	switch {
	case errors.Is(err, roost.ErrNoDir):
		return profile.Table{}, exit.Usagef("--roost names no directory")
	case err != nil:
		return profile.Table{}, &exit.Error{Kind: exit.Policy,
			Err: errors.New("--roost is refused: " + strings.TrimPrefix(err.Error(), "roost: "))}
	}
	return t, nil
}

// named makes the run one of the family called name in t: its seeds, and the name of its relay systems. No name is no
// family.
func (r *Run) named(t profile.Table, name string) error {
	r.FamilyName = name
	if name == "" {
		return nil
	}
	if !t.Has(name) {
		return exit.Usagef("--family names no family tyto or the roost has")
	}
	r.Family, r.Relay = t.Rules[name].Seeds, t.Rules[name].RelayName()
	return nil
}

// resumed configures a resume: every setting from the capture's journal, but for the caps, which may
// only be raised, and the leaf to pin; and the target, which must be the recorded one. Its sanitize phase, unless
// --raw is given, is settled afresh, as a first run's is.
func resumed(ctx context.Context, env Env, log *slog.Logger, eff config.Effective, table profile.Table, dir string,
	rawSet, insecure config.Value) (*Run, *sanitize.Plan, error) {
	raw := rawSet.Val == "true"
	run, err := reopened(eff, table, dir, raw)
	if err != nil {
		return nil, nil, err
	}
	// The sanitized output is the command line's alone, as every setting the first run could have given is.
	if eff["out"].From != "flag" {
		eff["out"] = config.Value{From: "default"}
	}
	plan, err := sanitizing(env, eff, raw, table.Rules[run.FamilyName].Sanitizer)
	if err != nil {
		return nil, nil, err
	}
	pin := run.resume.j.LeafSHA256
	if run.Pin != nil {
		pin = hex.EncodeToString(run.Pin)
	}
	log.Info("resuming", "target", run.Target.String(), "auth", run.Auth.name(), "leafSha256", pin)
	stdin, _ := env.Stdin.(*os.File)
	stderr, _ := env.Stderr.(*os.File)
	if run.Auth.User, run.Auth.Password, err = Credentials(ctx, eff["user"], eff["password"], stdin, stderr); err != nil {
		return nil, nil, err
	}
	inForce := effective(run.resume.j.Settings)
	for name, v := range eff {
		if rw, ok := rowOf(name); v.From == "flag" || v.From != "default" && ok && rw.resume == resumeTaken {
			inForce[name] = v
		}
	}
	inForce["out"] = eff["out"]
	log.Info("config", "settings", dump(inForce, dir, rawSet, insecure))
	if plan != nil && eff["key"].Val == "" {
		log.Info(sanitize.OwnKey)
	}
	return run, plan, nil
}

// reopened is the run that goes on with the capture at dir, checked against the settings a resume may give.
func reopened(eff config.Effective, table profile.Table, dir string, raw bool) (*Run, error) {
	for name, v := range eff {
		// --out names a resume's sanitized output; with --raw it would name the raw one, which --resume names.
		if rw, ok := rowOf(name); v.From == "flag" && (!ok || rw.resume == resumeRefused) && (raw || name != "out") {
			return nil, exit.Usagef("--%s cannot be given with --resume: the capture's first run set it", name)
		}
	}
	if eff["target"].Val == "" {
		return nil, exit.Usagef("--target is required with --resume: the capture's own target")
	}
	target, err := parseTarget(eff["target"].Val)
	if err != nil {
		return nil, err
	}
	run, err := Resume(dir)
	if err != nil {
		return nil, err
	}
	if eff["ca"].Val != "" && run.resume.j.LeafSHA256 != "" {
		return nil, exit.Usagef("ca cannot be given with --resume of a capture that holds its leaf: the leaf stays pinned")
	}
	if run.FamilyName != "" && eff["roost"].Val == "" {
		return nil, exit.Usagef("--roost is needed with --resume: the capture's first run named a family")
	}
	if err = run.named(table, run.FamilyName); err != nil {
		return nil, err
	}
	run.Target = target
	run.Clock, run.Dial, run.Resolver = clockHook(clock.Real()), dialHook((&net.Dialer{}).DialContext), net.DefaultResolver
	for _, rw := range settings {
		if v := eff[rw.Name]; rw.resume == resumeRaised && v.From == "flag" && !rw.raise(run, v.Val) {
			return nil, exit.Usagef("--%s with --resume is a %s no lower than the one in force", rw.Name, rw.Type)
		}
	}
	if run.Pin, err = parseFingerprint(eff["tls-fingerprint"].Val); err != nil {
		return nil, err
	}
	if err := run.checked(); err != nil {
		return nil, err
	}
	return run, nil
}

// dump is every flag's value and its source, by name, for one log line; a flag nothing sets has its
// empty default. --resume, --raw and --insecure are flags alone.
func dump(eff config.Effective, resume string, raw, insecure config.Value) slog.Value {
	attrs := make([]slog.Attr, 0, len(Flags))
	for _, f := range Flags {
		if f.Where == config.Alone || f.Secret {
			continue
		}
		v := eff[f.Name]
		attrs = append(attrs, slog.Group(f.Name, "value", v.Val, "source", cmp.Or(v.From, "default")))
	}
	from := "default"
	if resume != "" {
		from = "flag"
	}
	attrs = append(attrs, slog.Group("resume", "value", resume, "source", from))
	return slog.GroupValue(append(attrs, slog.Group("raw", "value", raw.Val, "source", raw.From),
		slog.Group("insecure", "value", insecure.Val, "source", insecure.From))...)
}

// alone is the boolean flag name of the command line alone, as set gives it or false, and its source.
func alone(set map[string]string, name string) (config.Value, error) {
	v, given := set[name]
	b, err := strconv.ParseBool(cmp.Or(v, "false"))
	if err != nil {
		return config.Value{}, exit.Usagef("--%s is a boolean", name)
	}
	from := "default"
	if given {
		from = "flag"
	}
	return config.Value{Val: strconv.FormatBool(b), From: from}, nil
}

// parseTarget takes https://host[:port] and nothing more; the error does not repeat it, since it
// may hold a password.
func parseTarget(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Path != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.User != nil || u.Opaque != "" {
		return nil, exit.Usagef("--target is https://host[:port]")
	}
	return u, nil
}

// maxCAFile bounds the ca file: certificates are small.
const maxCAFile = 1 << 20

// trusted is how a run takes the target's certificate when nothing pins it: verified by the CAs the ca file holds, by
// the system's when it names none, or unverified with --insecure.
func trusted(eff config.Effective, insecure bool) (*x509.CertPool, error) {
	ca := eff["ca"].Val
	switch {
	case ca == "":
		return nil, nil
	case insecure:
		return nil, exit.Usagef("ca and --insecure are not taken together")
	}
	data, err := atrest.ReadFile(ca, maxCAFile)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(data) {
		return nil, exit.Usagef("ca names no file of certificates")
	}
	return roots, nil
}

// parseFingerprint reads a SHA-256 in hex, colons allowed; empty pins nothing.
func parseFingerprint(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	sum, err := hex.DecodeString(strings.ReplaceAll(s, ":", ""))
	if err != nil || len(sum) != 32 {
		return nil, exit.Usagef("--tls-fingerprint is a SHA-256 in hex")
	}
	return sum, nil
}

// maxBodyCeiling bounds --max-body: a body the run reads is held in memory whole.
const maxBodyCeiling = capdir.MaxBody

// parseSize reads a decimal count of bytes, or of KiB or MiB with that suffix.
func parseSize(s string) (int64, bool) {
	unit := int64(1)
	for _, u := range []struct {
		suffix string
		size   int64
	}{{"KiB", 1 << 10}, {"MiB", 1 << 20}} {
		if n, found := strings.CutSuffix(s, u.suffix); found {
			s, unit = n, u.size
		}
	}
	if s == "" || s[0] < '0' || s[0] > '9' {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n > math.MaxInt64/unit {
		return 0, false
	}
	return n * unit, true
}

// Credentials are the user and the password as the settings resolved them, from the environment alone, prompting on
// prompt for one unset when stdin and prompt are both terminals, the password without echo. One unset otherwise is a
// usage error, as is ctx ending at the prompt, which puts the terminal back as it found it.
func Credentials(ctx context.Context, userSetting, passwordSetting config.Value, stdin, prompt *os.File) (user, password string,
	err error) {
	user, password = userSetting.Val, passwordSetting.Val
	haveUser, havePassword := userSetting.From != "", passwordSetting.From != ""
	if haveUser && havePassword {
		return user, password, nil
	}
	fd := int(stdin.Fd()) // a nil file's is -1, which is no terminal
	saved, err := term.GetState(fd)
	if err != nil || !term.IsTerminal(int(prompt.Fd())) {
		return "", "", errNoTerminal
	}
	type typed struct {
		user, password string
		err            error
	}
	done := make(chan typed, 1)
	go func() {
		var t typed
		t.user, t.password, t.err = ask(stdin, prompt, user, password, haveUser, havePassword)
		done <- t
	}()
	select {
	case t := <-done:
		return t.user, t.password, t.err
	case <-ctx.Done():
		return "", "", errors.Join(exit.Usagef("stopped by a signal at the prompt"), term.Restore(fd, saved))
	}
}

var errNoTerminal = exit.Usagef(
	"TYTO_USER and TYTO_PASSWORD are not both set, and standard input and error are not both terminals")

// ask prompts for whichever of the user and the password is not had.
func ask(stdin *os.File, prompt io.Writer, user, password string, haveUser, havePassword bool) (string, string, error) {
	if !haveUser {
		fmt.Fprint(prompt, "User: ")
		var err error
		if user, err = readLine(stdin); err != nil {
			return "", "", exit.Usagef("reading the user: %v", err)
		}
	}
	if !havePassword {
		fmt.Fprint(prompt, "Password: ")
		b, err := term.ReadPassword(int(stdin.Fd()))
		fmt.Fprintln(prompt)
		if err != nil {
			return "", "", exit.Usagef("reading the password: %v", err)
		}
		password = string(b)
	}
	return user, password, nil
}

// readLine reads up to a newline a byte at a time, so that nothing typed after it is taken.
func readLine(r io.Reader) (string, error) {
	var line []byte
	var b [1]byte
	for {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", err
		}
		if b[0] == '\n' {
			return string(line), nil
		}
		line = append(line, b[0])
	}
}

// TagFlags are tyto capture tag's, read from the command line alone.
var TagFlags = []config.Flag{
	{Name: "in", Help: "the capture directory, raw or sanitized, which must be complete; required"},
	{Name: "state", Help: "the states the capture shows, comma-separated, in place of any it records"},
	{Name: "unit", Help: "the opaque label of the unit the capture is of, in place of any it records"},
	{Name: "family", Help: "the family the capture is read as, in place of any it records"},
}

// Tag is tyto capture tag, given the flags set, by name: it records the states, the unit and the family the capture
// directory --in shows, as a run given --state, --unit and --family records them; a flag not given leaves what the
// capture records. With no roost to look in, a family is held to the form of a family's name alone. Its error carries the
// exit code (exit.Code).
func Tag(set map[string]string) error {
	in, unit, family := set["in"], set["unit"], set["family"]
	var states []string
	if set["state"] != "" {
		states = strings.Split(set["state"], ",")
	}
	switch {
	case in == "":
		return exit.Usagef("--in is required")
	case set["state"] == "" && unit == "" && family == "":
		return exit.Usagef("--state, --unit or --family is required")
	case !capdir.ValidStates(states):
		return exit.Usagef("--state is at most 8 different ids, each of lower-case words joined by hyphens")
	case unit != "" && !capdir.ValidUnit(unit):
		return exit.Usagef("--unit is a lower-case label of at most 32 characters")
	case family != "" && !roost.ValidID(family):
		return exit.Usagef("--family is a family's name: a letter or digit, then at most 127 letters, digits, dots, " +
			"underscores and hyphens")
	}
	lock, err := atrest.Lock(clockHook(clock.Real()), in, true)
	if err != nil {
		return exit.Usagef("--in is no capture directory, or is locked by another run")
	}
	defer lock.Close()
	switch err := capdir.SetTags(in, states, unit, family); {
	case err == nil:
		return nil
	case errors.Is(err, capdir.ErrIncomplete):
		return exit.Usagef("the capture is not complete")
	case errors.Is(err, capdir.ErrUntaggable):
		return exit.Usagef("--in is no capture directory that can be tagged")
	default:
		return &exit.Error{Kind: atrest.Kind(err), Err: errors.New("the tags could not be written")}
	}
}
