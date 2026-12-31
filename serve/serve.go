// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/sineferro/libhootl/cli/exitcode"
	process "github.com/sineferro/libhootl/cli/program"
	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/files/secret"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/program/config"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/placement"
	"github.com/sineferro/tyto/internal/provenance"
	"github.com/sineferro/tyto/internal/roostcheck"
	"github.com/sineferro/tyto/internal/testca"
	"github.com/sineferro/tyto/machine/software"
	"github.com/sineferro/tyto/node"
)

// Program is tyto, to the commands that name it.
var Program = config.Program{Name: "tyto", Env: "TYTO_", Other: "ROOST_", Roost: "tyto roost"}

// Flags are tyto serve's settings, each read from its flag or the --config file, the roost from TYTO_ROOST too, and
// --config, read from the command line alone. The operator API's tokens come from the environment or from a file alone, and
// the admin's is drawn where neither gives it and the operator listener is private.
var Flags = []config.Flag{
	{Name: "replay", Help: "the capture directory to serve, or to model with --platform; with --platform alone, the tree's " +
		"own capture is served"},
	{Name: "family", Help: "the capture's controller family; the one the capture records, by default; only with --replay"},
	{Name: "roost", Env: "TYTO_ROOST", Help: "the roost whose families load beside tyto's own"},
	RevisionFlag,
	{Name: "addr", Default: ":8443", Help: "the Redfish listener's host:port"},
	{Name: "admin-addr", Default: "127.0.0.1:9443", Help: "the operator listener's address:port, which has no name, or unix: " +
		"and the whole path of a socket"},
	{Name: "ipmi-addr", Default: ":8623", Help: "the IPMI over LAN listener's host:port, over UDP; only where the platform " +
		"serves it, or the BMC is emulated"},
	{Name: "admin-token", Env: "TYTO_ADMIN_TOKEN", Secret: true},
	{Name: "admin-cert", Help: "file of the certificate the operator listener shows, in PEM with its chain, which has it speak " +
		"TLS; read again at each connection, so that it may be replaced while the node runs; needs --admin-key; not at a unix " +
		"socket"},
	{Name: "admin-key", Help: "file of the key of --admin-cert, in PEM, read again with it"},
	{Name: "admin-token-file", Help: "file of the operator API's token, in place of TYTO_ADMIN_TOKEN, made with a new " +
		"token if it is not there, and read again at each request, so that it may be replaced while the node runs"},
	{Name: "admin-read-token", Env: "TYTO_ADMIN_READ_TOKEN", Secret: true},
	{Name: "admin-read-token-file", Help: "file of up to 64 tokens of the operator API that may only read, one per line, in " +
		"place of TYTO_ADMIN_READ_TOKEN, read again at each request, so that one may be added or ended while the node runs"},
	{Name: "accounts", Help: "file of the accounts that may log in, one user:password:role per line; over " +
		"the settings file; with none, one Administrator is generated, unless the bmc is emulated, whose " +
		"firmware has its own"},
	{Name: "insecure-files", Default: "false", Type: "bool", Bare: "true", Help: "take the files of --accounts, " +
		"--admin-token-file, --admin-read-token-file, --admin-key and, where it holds hmc-password, --vm even where their " +
		"group or others can read or write them"},
	{Name: "count", Default: "1", Type: "count", Help: "the number of nodes to serve, from 1 to 64"},
	{Name: "deployment-id", Help: "the deployment the nodes' identities are drawn for; with --count above 1, " +
		"or set, each node serves its own"},
	{Name: "node-number", Default: "1", Type: "number", Help: "the number in the deployment of the first node served, whose " +
		"identity it takes, so that nodes started one by one differ; with --count, up to 64; needs --deployment-id"},
	{Name: "identity", Help: "YAML file of numbers that the nodes start with, real ones too: under nodes, by the node's " +
		"number and the part, serial, part-number, uuid, guid, mac.<port> and guid.<port>, as machine-replace takes them, or " +
		"by the path of a Redfish resource, mac, serial, part-number and uuid, as machine-identity takes them; what is left " +
		"out follows from an address given or is as without the file; only with a modelled node"},
	{Name: "place", Type: "name=value", Help: "the value every node shows at a place that the platform's placement names, as " +
		"slot=12 or slot=12,index=11; one not given shows as captured"},
	{Name: "test-ca", Default: "false", Type: "bool", Bare: "true", Help: "attest with a test CA whose root is drawn " +
		"from --deployment-id: the certificates and signed measurements of the parts a platform measures are re-signed " +
		"under it; the operator API gives its root"},
	{Name: "inventory", Help: "the file to write each node's record to"},
	{Name: "alarms", Default: "on", Help: "on, or off to start every alarm of a modelled node's machine turned off, which " +
		"tells nothing until the operator API turns it on"},
	{Name: "graphql", Default: "true", Type: "bool", Bare: "true", Help: "have the operator API of a modelled node answer " +
		"questions in GraphQL, each of which takes some memory while it is answered"},
	{Name: "replay-writes", Default: "refuse", Help: "what a write does: refuse, as the family refuses it, or pin, " +
		"stored as an operator pin"},
	{Name: "platform", Help: "the platform tree of --roost to model the capture on"},
	{Name: "bundle", Help: "the bundle of the --platform tree the node runs; the tree's only one, by default"},
	{Name: "scenario", Help: "the scenario of --roost to serve at its start: the machine's tree at the bundle it names, with " +
		"the machine's own capture; excludes --replay, --platform, --bundle and --family"},
	{Name: "machine", Help: "the machine the scenario starts; the only one it applies to, by default; only with --scenario"},
	{Name: "vm", Help: "YAML file that has the node run the host of the computer its BMC powers as a virtual machine: " +
		"qemu (the program, required unless --emulate is given: then the host runs as a virtual machine only where it is), " +
		"architecture (the host's, x86-64 by default, or aarch64), code and vars (the firmware's code and variables template, " +
		"both or neither; " +
		"beside the program by default), memory (MiB, 2048 by default), processors (2 by default), disk (MiB of each disk " +
		"made, 1024 by default), accelerator (kvm, without which the start is refused, or tcg, software emulation; if left " +
		"out, the system's own where it can be had, else tcg), directory (the node's files, required) and network (where " +
		"the first network card leads: tap, or the unrestricted user network with tftp, bootfile and http; nowhere " +
		"if left out) or in its place cards (where each card leads, by its Id: these, a pair of unix sockets, or nowhere, " +
		"the speed it shows, and its model, virtio or e1000e), unlisted-cards (cards that Redfish shows nothing of, each with " +
		"mac, socket and peer), slots (by number, 1 to 8, " +
		"vfio-user: the socket on which another program serves the PCI device in that slot of the guest, " +
		"functions: the count of its virtual functions and the vfio-user of each, %f in it its number, and part: the part of " +
		"the machine that the device comes and goes with, or none), virtio-console (the socket at which another program " +
		"listens for a console of the guest beside the serial ports), virtio-ports (serial ports of the guest, each " +
		"with name and the socket at which another program listens), orders (the socket at which another program has " +
		"orders for the computer), state-port (true for a port on which the guest reads the state of its machine), " +
		"pci-layout (true to show the guest the PCI layout that the platform tree has of the computer), and hmc-user and " +
		"hmc-password " +
		"(the account the bmc logs in to an hmc --emulate runs with, by Basic authentication on each request it " +
		"relays, never with the client's own login; without them the hmc is asked with no login, and answers only what its " +
		"firmware serves without one); only with a modelled node whose " +
		"BMC powers a computer that has a host. The program runs in its seccomp sandbox, which denies it spawning, raising " +
		"its privileges, setting its resources and what is obsolete: Linux alone has it"},
	{Name: "host-program", Help: "a program that the node runs as the software of the host of the computer its BMC " +
		"powers, from the end of each boot until that host shuts down, is reset or loses its power: a path, or a name looked " +
		"up on the path of programs. It is given no arguments; TYTO_NODE, TYTO_COMPUTER, TYTO_SERIAL and TYTO_UUID in its " +
		"environment say which host it is, and its standard streams are the host's serial console. It runs as you do, in no " +
		"sandbox. What it started ends with it, but for a process of another user, as sudo starts one, what a daemon runs for " +
		"it, as a container, and, on any system but Linux, what left its process group. Only with a modelled node whose " +
		"BMC powers a computer that has a host; excludes a --vm file that gives qemu"},
	{Name: "no-sandbox", Default: "false", Type: "bool", Bare: "true", Help: "run the --vm program and the --emulate " +
		"emulator outside their sandbox, which leaves the firmware's system calls unfiltered: for macOS, the BSDs and a " +
		"program built without seccomp; only with --vm or --emulate"},
	{Name: "emulate", Help: "the controllers to run from their own firmware images in an emulator, as the platform tree's " +
		"emulation file for each says: bmc, hmc, or both as bmc,hmc. The node still listens on --addr and --ipmi-addr and " +
		"hands what comes, unread, to an emulated bmc's own services, so that only faults of a connection or a datagram apply, " +
		"and the operator's calls on the simulated controller are refused. An emulated hmc answers what the bmc relays to it. " +
		"Needs --image and --vm, whose file gives emulator (the program that runs the image, required) and directory " +
		"(required); only with a modelled node. The emulator runs in its seccomp sandbox, which Linux alone has: elsewhere " +
		"give --no-sandbox"},
	{Name: "image", Type: "controller=FILE", Help: "the firmware image of each controller --emulate runs, as bmc=FILE or " +
		"bmc=FILE,hmc=FILE; one that the emulation file does not list runs too, with a warning"},
	{Name: "seed", Help: "the node's seed, in hex, from which every draw is made, so that a run repeats: session ids and " +
		"tokens, IPMI sessions, the draws of protocol faults and of desync. Two runs of one seed repeat each other, so a login " +
		"recorded in one works in the other; drawn afresh for each node where not given; status reports it"},
	{Name: "end-with-stdin", Default: "false", Type: "bool", Bare: "true", Help: "end the run, as SIGTERM does, once standard " +
		"input ends, which it reads and drops: a program that holds the other end of a pipe has the node end with it, however " +
		"it ends itself"},
	{Name: "config", Where: config.Alone, Help: "YAML file of flag values"},
}

// RevisionFlag is the opaque label of a roost's revision, which status and roost check show beside its digest.
var RevisionFlag = config.Flag{Name: "roost-revision", Env: "TYTO_ROOST_REVISION", Help: "an opaque label of the " +
	"roost's revision, shown beside its digest; at most 128 bytes of printable ASCII, with no space; none when empty"}

// Revision is the revision label the settings eff give, none where they give the empty one.
func Revision(eff config.Effective) (string, error) {
	v := eff[RevisionFlag.Name].Val
	if !provenance.ValidRevision(v) {
		return "", exit.Usagef("--roost-revision is at most 128 bytes of printable ASCII, with no space")
	}
	return v, nil
}

// Env is what tyto serve takes from its process: its output, which names each node's addresses; its log; and the
// clock, which is the system's when nil.
type Env struct {
	Stdin          io.Reader // read only with --end-with-stdin
	Stdout, Stderr io.Writer
	Clock          clock.Clock
	// Getenv reads the environment; nil reads none.
	Getenv func(string) (string, bool)
}

// Main is tyto serve, given the flags set, by name. It serves until ctx ends or a signal comes, and its error carries
// the exit code (exit.Code).
func Main(ctx context.Context, env Env, set map[string]string) error {
	if env.Clock == nil {
		env.Clock = clock.Real()
	}
	process.OutliveReaders() // a node ends when it is told to, not when the program that its log is piped to ends
	return serve(ctx, env, set)
}

func refusal(kind exit.Kind, msg string) error {
	return &exit.Error{Kind: kind, Err: errors.New(msg)}
}

func serve(ctx context.Context, env Env, set map[string]string) error {
	env.Stderr = &locked{w: env.Stderr} // the nodes and what they read from files all tell of themselves on it
	cfg, req, dir, many, err := settings(env, set)
	if err != nil {
		return err
	}
	sandboxed := (cfg.Host == nil || !cfg.Host.NoSandbox) && (cfg.Emulate == nil || !cfg.Emulate.NoSandbox) &&
		(cfg.EmulateHMC == nil || !cfg.EmulateHMC.NoSandbox)
	var r *roostdir.Roost
	if dir != "" {
		if r, err = roostdir.Open(dir); err != nil {
			return roostRefused(err)
		}
		defer r.Close()
	}
	var preload []node.Entry
	if many.scenario != "" {
		if req, preload, err = scenarioStart(r, many.table, many.scenario, many.machine); err != nil {
			return err
		}
	}
	res, err := admission.Resolve(r, req)
	if refusedAs(err, admission.KindFamily) {
		return exit.Usagef("--family is needed: the capture records no family this build has profiles for")
	}
	if err != nil {
		return refusedNode(err, sandboxed)
	}
	if r != nil {
		if cfg.RoostDigest, err = r.Digest(); err != nil {
			return roostRefused(err)
		}
	}
	cfg.Log = env.Stderr
	cfg.Level = admission.LevelOf(r, req)
	// Before a node runs a host, whose process a signal that ended this one would leave running where the system does not
	// end a child with its parent.
	ctx, stop := signal.NotifyContext(ctx, exit.Signals()...)
	defer stop()
	if many.endWithStdin {
		var end context.CancelFunc
		ctx, end = context.WithCancel(ctx)
		defer end()
		go func() {
			_, _ = io.Copy(io.Discard, env.Stdin)
			end()
		}()
	}
	nodes, err := node.Bind(res, cfg, many.Replicas, env.Clock)
	if err != nil {
		return refusedNode(err, sandboxed)
	}
	for _, n := range nodes {
		if node.Preload(n, preload) != nil {
			closed(nodes)
			return refusal(exit.Policy, "the scenario's schedule is refused by the node")
		}
	}
	if many.inventory != "" {
		err := writeInventory(many.inventory, nodes, many.First, firstAdministrator(cfg.Accounts), cfg.Admin.Cert != "")
		if err != nil {
			closed(nodes)
			return err
		}
	}
	for _, w := range nodes[0].Validity().Warnings {
		fmt.Fprintf(cfg.Log, "tyto serve: %s\n", w)
	}
	if many.Count > 1 && !many.Deployed {
		fmt.Fprintln(cfg.Log, "tyto serve: no deployment id: the nodes' identities are drawn for the empty one")
	}
	if many.unused > 0 {
		fmt.Fprintf(cfg.Log, "tyto serve: nodes of the file of --identity that are not in this run: %d\n", many.unused)
	}
	if cfg.Generated {
		// The password goes in no log: the inventory, readable by its owner alone, is the one place it is written.
		a, where := cfg.Accounts[0], "name --inventory to have its password written"
		if many.inventory != "" {
			where = "its password is in the inventory " + many.inventory
		}
		fmt.Fprintf(cfg.Log, "tyto serve: no accounts given: generated the %s %s; %s\n", a.RoleID, a.UserName, where)
	}
	if err := announce(env.Stdout, nodes, nodes[0].AdminReady().Token); err != nil {
		closed(nodes)
		// The inventory may hold a generated password, for nodes that now never serve.
		if many.inventory != "" {
			_ = os.Remove(many.inventory)
		}
		return err
	}
	return node.ServeAll(ctx, nodes)
}

// announce tells each node's addresses and then the drawn token, if there is one: on standard output alone, so that no
// log holds it.
func announce(w io.Writer, nodes []*node.Node, token string) error {
	var b strings.Builder
	for _, n := range nodes {
		fmt.Fprintf(&b, "redfish %s\nadmin %s\n", n.RedfishAddr(), adminAddr(n))
		if a := n.IPMIAddr(); a != nil {
			fmt.Fprintf(&b, "ipmi %s\n", a)
		}
	}
	if token != "" {
		fmt.Fprintf(&b, "token %s\n", token)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// adminAddr is where n's operator listener is bound, in the form that --admin-addr takes.
func adminAddr(n *node.Node) string {
	a := n.AdminAddr()
	if a.Network() == "unix" {
		return "unix:" + a.String()
	}
	return a.String()
}

func closed(nodes []*node.Node) {
	for _, n := range nodes {
		n.Close()
	}
}

// replicaSettings are the settings beyond the node's own: serving more than one node, or one node of a deployment, and
// the scenario that picks the start, with the families it is judged by.
type replicaSettings struct {
	node.Replicas
	inventory, scenario, machine string
	table                        profile.Table
	endWithStdin                 bool
	unused                       int // nodes of the file of --identity that others serve
}

// maxCount is the most nodes of a deployment, and so the last one's number.
const maxCount, maxSeed = 64, 64

// listenerFlags are the flags that give the addresses of a node's listeners.
var listenerFlags = map[string]string{node.RedfishListener: "--addr", node.AdminListener: "--admin-addr",
	node.IPMIListener: "--ipmi-addr"}

// refusedNode is the exit a node that cannot start takes: a refusal as its kind's, a bind failure as a usage error. A program
// that did not start is told of --no-sandbox where it ran sandboxed.
func refusedNode(err error, sandboxed bool) error {
	switch {
	case errors.Is(err, node.ErrIdentities):
		return exit.Usagef("the capture's identities cannot be drawn apart for so many nodes: serve fewer, or from a lower " +
			"--node-number")
	case errors.Is(err, node.ErrPlaced):
		return exit.Usagef("--place: a bmc that --emulate runs from its own firmware shows no place given")
	case errors.Is(err, node.ErrPort):
		return exit.Usagef("--count runs a node's ports past 65535")
	case errors.Is(err, node.ErrAddr):
		return exit.Usagef("--addr, --admin-addr and --ipmi-addr must each name an address")
	case errors.Is(err, node.ErrTestCA):
		return exit.Usagef("--test-ca serves a platform that attests its parts: this one attests none")
	case errors.Is(err, node.ErrNoHost):
		return exit.Usagef("--vm runs a host, as --host-program does: the node is not modelled or its BMC powers no computer " +
			"that has one")
	case errors.Is(err, software.ErrProgram):
		return exit.Usagef("--host-program: the program is not found or cannot be run")
	case errors.Is(err, node.ErrHost):
		return hostRefused(err, sandboxed)
	case errors.Is(err, node.ErrNoController):
		return exit.Usagef("--emulate %s: the platform's topology lists no such controller", controllerOf(err))
	case errors.Is(err, node.ErrNoEmulation):
		return exit.Usagef("--emulate runs a controller of a modelled node: the node is not modelled, or its platform has no "+
			"emulation/%s.yaml", controllerOf(err))
	case errors.Is(err, node.ErrNoRecipe):
		return exit.Usagef("--emulate: no recipe of emulation/%[1]s.yaml holds for the level of the %[1]s in the bundle",
			controllerOf(err))
	case errors.Is(err, node.ErrEmulated):
		return emulatedRefused(controllerOf(err), err, sandboxed)
	case errors.Is(err, node.ErrConfig):
		return exit.Usagef("the node is missing a setting")
	}
	if e, ok := errors.AsType[*node.ListenError](err); ok && e.Err != nil {
		return &exit.Error{Kind: exit.Kind(exitcode.Of(e.Err)), Err: insecureHint(e.Err)}
	} else if ok {
		return exit.Usagef("cannot listen on %s", listenerFlags[e.Listener])
	}
	if e, ok := errors.AsType[*node.StatedError](err); ok {
		return exit.Usagef("--identity: %v", e)
	}
	if e, ok := errors.AsType[*placement.ValueError](err); ok {
		return exit.Usagef("--place %s: %v", e.Name, e)
	}
	var ref *admission.Refusal
	if errors.As(err, &ref) {
		return &exit.Error{Kind: ref.Kind.Exit(), Err: roostcheck.Refused(ref)}
	}
	return err
}

// insecureHint says of a file that is open to others how to have it taken all the same.
func insecureHint(err error) error {
	if errors.Is(err, secret.ErrOpen) {
		return fmt.Errorf("%w, or give --insecure-files", err)
	}
	return err
}

// controllerOf is the id of the controller that err says cannot be emulated.
func controllerOf(err error) string {
	if e, ok := errors.AsType[*node.EmulationError](err); ok {
		return e.Controller
	}
	return "bmc"
}

// locked serialises the writes of nodes that share one writer.
type locked struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *locked) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// settings reads the flags, the environment the settings name, the file --config names and the defaults, in that order.
// The roost is the directory --roost names, not yet opened.
func settings(env Env, set map[string]string) (cfg node.Config, req admission.Request, dir string, many replicaSettings,
	err error) {
	eff, rerr := config.Env{Program: Program, Stderr: env.Stderr, Getenv: env.Getenv}.Settings(Flags, set)
	if errors.Is(rerr, config.ErrFile) {
		return cfg, req, "", many, exit.Usagef("%v", config.ErrFile)
	}
	if rerr != nil {
		return cfg, req, "", many, rerr
	}
	table, err := started(eff)
	if err != nil {
		return cfg, req, "", many, err
	}
	if cfg, many, err = nodeSettings(env, eff); err != nil {
		return cfg, req, "", many, err
	}
	if err := guestSettings(env, &cfg, eff, many.Replicas); err != nil {
		return cfg, req, "", many, err
	}
	replay := eff["replay"].Val
	many.scenario, many.machine, many.table = eff["scenario"].Val, eff["machine"].Val, table
	req = admission.Request{Platform: eff["platform"].Val, Bundle: eff["bundle"].Val, Family: eff["family"].Val}
	cfg.PinWrites = eff["replay-writes"].Val == "pin"
	if replay == "" {
		return cfg, req, eff["roost"].Val, many, nil
	}
	if info, err := os.Stat(replay); err != nil {
		return cfg, req, "", many, exit.Usagef("--replay names nothing readable")
	} else if !info.IsDir() {
		return cfg, req, "", many, exit.Usagef("--replay names no capture directory")
	}
	req.Capture = &admission.Capture{Dir: replay}
	return cfg, req, eff["roost"].Val, many, nil
}

// started judges what the node is started from, and gives the families --family and the roost may name.
func started(eff config.Effective) (profile.Table, error) {
	bad := func(msg string) (profile.Table, error) { return profile.Table{}, exit.Usagef("%s", msg) }
	replay, platformName := eff["replay"].Val, eff["platform"].Val
	scenario, machine := eff["scenario"].Val, eff["machine"].Val
	switch {
	case scenario != "" && (replay != "" || platformName != "" || eff["bundle"].Val != "" || eff["family"].Val != ""):
		return bad("--scenario starts the node by itself: it excludes --replay, --platform, --bundle and --family")
	case scenario != "" && eff["roost"].Val == "":
		return bad("--scenario names a scenario of the roost: name it with --roost")
	case machine != "" && scenario == "":
		return bad("--machine names the machine a --scenario starts: name the scenario too")
	case scenario != "":
	case replay == "" && platformName == "":
		return bad("name the capture directory to serve with --replay, or a tree to model with --platform")
	case replay == "" && eff["family"].Val != "":
		return bad("--family names the family of the capture --replay serves: the tree's own capture needs none")
	case platformName == "" && eff["bundle"].Val != "":
		return bad("--bundle names a bundle of the --platform tree: name the platform too")
	case platformName != "" && eff["roost"].Val == "":
		return bad("--platform names a tree of the roost: name it with --roost")
	}
	table, err := families(eff["roost"])
	if err != nil {
		return profile.Table{}, err
	}
	if f := eff["family"]; f.Val != "" && !table.Has(f.Val) {
		return bad("--family names no family this build has profiles for")
	}
	return table, nil
}

// nodeSettings are the settings of the node itself and of how many run.
func nodeSettings(env Env, eff config.Effective) (cfg node.Config, many replicaSettings, err error) {
	bad := func(format string, a ...any) (node.Config, replicaSettings, error) {
		return cfg, many, exit.Usagef(format, a...)
	}
	cfg = node.Config{RedfishAddr: eff["addr"].Val, IPMIAddr: eff["ipmi-addr"].Val}
	if _, perr := strconv.ParseBool(eff["insecure-files"].Val); perr != nil {
		return bad("--insecure-files is true or false")
	}
	if cfg.Admin, err = adminSettings(eff); err != nil {
		return cfg, many, err
	}
	if cfg.GraphQL, err = strconv.ParseBool(eff["graphql"].Val); err != nil {
		return bad("--graphql is true or false")
	}
	alarms := eff["alarms"].Val
	if alarms != "on" && alarms != "off" {
		return bad("--alarms is on or off")
	}
	cfg.AlarmsOff = alarms == "off"
	if writes := eff["replay-writes"].Val; writes != "refuse" && writes != "pin" {
		return bad("--replay-writes is refuse or pin")
	}
	if cfg.RoostRevision, err = Revision(eff); err != nil {
		return cfg, many, err
	}
	if cfg.RoostRevision != "" && eff["roost"].Val == "" {
		return bad("--roost-revision labels the roost: name it with --roost")
	}
	if v := eff["seed"]; v.From != "" {
		if cfg.Seed, err = hex.DecodeString(v.Val); err != nil || len(cfg.Seed) == 0 || len(cfg.Seed) > maxSeed {
			return bad("--seed is from 1 to 64 bytes, written in hex")
		}
	}
	many.Count, err = strconv.Atoi(eff["count"].Val)
	if err != nil || many.Count < 1 || many.Count > maxCount {
		return bad("--count is a number of nodes from 1 to 64")
	}
	d := eff["deployment-id"]
	if d.From != "" && d.Val == "" {
		return bad("--deployment-id is empty: name the deployment")
	}
	many.First, err = strconv.Atoi(eff["node-number"].Val)
	if err != nil || many.First < 1 || many.First+many.Count-1 > maxCount {
		return bad("--node-number is from 1 to 64, and so is the number of the last node of --count")
	}
	if many.First > 1 && d.From == "" {
		return bad("--node-number is a node's in a deployment: name it with --deployment-id")
	}
	if cfg.Place, err = placesOf(eff["place"]); err != nil {
		return cfg, many, err
	}
	many.Deployment, many.Deployed, many.inventory = d.Val, d.From != "", eff["inventory"].Val
	if f := eff["identity"]; f.From != "" {
		if eff["replay"].Val != "" && eff["platform"].Val == "" {
			return bad("--identity names numbers of a modelled node: name --platform or --scenario")
		}
		if many.Stated, err = identityFile(f.Val); err != nil {
			return cfg, many, err
		}
		if eff["node-number"].From != "default" && many.Count == 1 { // the file may be that of the whole deployment
			all := len(many.Stated)
			maps.DeleteFunc(many.Stated, func(n int, _ map[string]map[string]string) bool {
				return n != many.First && n <= maxCount
			})
			many.unused = all - len(many.Stated)
		}
	}
	if many.endWithStdin, err = strconv.ParseBool(eff["end-with-stdin"].Val); err != nil {
		return cfg, many, exit.Usagef("--end-with-stdin is true or false")
	}
	if on, perr := strconv.ParseBool(eff["test-ca"].Val); perr != nil {
		return bad("--test-ca is true or false")
	} else if on {
		if cfg.TestCA, err = testca.New(d.Val); err != nil {
			return bad("--test-ca draws its root from --deployment-id: name the deployment")
		}
	}
	if f := eff["inventory"]; f.From != "" && f.Val == "" {
		return bad("--inventory is empty: name the file to write")
	}
	cfg.Accounts, cfg.Generated, err = accounts(eff)
	return cfg, many, err
}

// placesOf are the values that --place gives, by the name of the place.
func placesOf(v config.Value) (map[string]string, error) {
	if v.From == "" {
		return nil, nil
	}
	out := map[string]string{}
	for part := range strings.SplitSeq(v.Val, ",") {
		name, value, named := strings.Cut(part, "=")
		if _, twice := out[name]; !named || twice || !platform.IsName(name) {
			return nil, exit.Usagef("--place is name=value, once for each place, as slot=12,index=11; no value holds a comma")
		}
		out[name] = value
	}
	return out, nil
}

// guestSettings adds to cfg the host and the emulated controllers that --vm, --host-program and --emulate give each of the
// nodes.
func guestSettings(env Env, cfg *node.Config, eff config.Effective, nodes node.Replicas) (err error) {
	replay, platformName := eff["replay"].Val, eff["platform"].Val
	unsandboxed, perr := strconv.ParseBool(eff["no-sandbox"].Val)
	switch {
	case perr != nil:
		return exit.Usagef("--no-sandbox is true or false")
	case unsandboxed && eff["vm"].From == "" && eff["emulate"].From == "":
		return exit.Usagef("--no-sandbox runs the host of --vm or the emulator of --emulate outside the sandbox: " +
			"name --vm or --emulate too")
	}
	switch f := eff["vm"]; {
	case eff["emulate"].From != "" || eff["image"].From != "":
		modelled := replay == "" || platformName != ""
		if cfg.Host, cfg.Emulate, cfg.EmulateHMC, err = emulation(eff, !modelled, runtime.GOOS, unsandboxed); err != nil {
			return err
		}
	case f.From != "":
		if replay != "" && platformName == "" {
			return exit.Usagef("--vm runs the host of a modelled node: name --platform or --scenario")
		}
		if cfg.Host, err = hostSettings(f.Val); err != nil {
			return err
		}
	}
	if p := eff["host-program"]; p.From != "" {
		switch cfg.HostProgram = p.Val; {
		case p.Val == "":
			return exit.Usagef("--host-program is empty: name the program")
		case replay != "" && platformName == "":
			return exit.Usagef("--host-program is the software of a modelled node's host: name --platform or --scenario")
		case cfg.Host != nil:
			return exit.Usagef("--host-program and the qemu of --vm each run the host: give one of the two")
		}
	}
	if cfg.Emulate != nil && cfg.Generated {
		// The firmware has its own accounts: a generated one would be a login that does not work.
		cfg.Accounts, cfg.Generated = nil, false
	}
	if cfg.Host != nil {
		cfg.Host.NoSandbox = unsandboxed
		if nodes.Count > 1 && shares(cfg.Host) {
			return exit.Usagef("--vm: a tap or a socket is one node's: put %%n in its name, for the node's number, to run " +
				"several")
		}
		if meets(cfg.Host, nodes.First, nodes.Count) {
			return exit.Usagef("--vm: the sockets of two nodes have one name, as their numbers run into what is beside them: " +
				"keep %%n and %%f apart, as in card-%%n.vf%%f")
		}
		return crowded(env, cfg.Host.Slots, nodes.Count)
	}
	return nil
}

// emulation is the host and the emulated controllers that --emulate, --image and the settings file --vm give, a replay being
// a start with no platform to model, on the system goos, whose emulator runs outside its sandbox where unsandboxed. The host
// is nil where the file gives no qemu, and each controller where --emulate does not name it.
func emulation(eff config.Effective, replay bool, goos string, unsandboxed bool) (h *node.HostVM, bmc, hmc *node.EmulatedBMC,
	err error) {
	emu, image, file := eff["emulate"], eff["image"], eff["vm"]
	bad := func(format string, a ...any) (*node.HostVM, *node.EmulatedBMC, *node.EmulatedBMC, error) {
		return nil, nil, nil, exit.Usagef(format, a...)
	}
	switch {
	case emu.From == "":
		return bad("--image is the firmware image of a controller --emulate runs: name it with --emulate")
	case goos != "linux" && !unsandboxed:
		return bad("--emulate runs its emulator in a sandbox that only Linux has: give --no-sandbox")
	}
	images := map[string]string{}
	for c := range strings.SplitSeq(emu.Val, ",") {
		if c != "bmc" && c != "hmc" {
			return bad("--emulate names a controller that cannot be emulated: bmc and hmc only")
		}
		if _, twice := images[c]; twice {
			return bad("--emulate names a controller twice")
		}
		images[c] = ""
	}
	switch {
	case replay:
		return bad("--emulate runs a controller of a modelled node: name --platform or --scenario")
	case image.From == "":
		return bad("--emulate needs the firmware image of each controller it names: give --image bmc=FILE or hmc=FILE")
	}
	for _, part := range imageList(image.Val) {
		name, path, named := strings.Cut(part, "=")
		if was, wanted := images[name]; !named || path == "" || !wanted || was != "" {
			return bad("--image is controller=FILE, once for each controller --emulate runs, as bmc=FILE,hmc=FILE")
		}
		images[name] = path
	}
	for c, path := range images {
		if path == "" {
			return bad("--emulate %s needs its firmware image: give --image %s=FILE", c, c)
		}
	}
	if file.From == "" {
		return bad("--emulate needs --vm, the settings file that gives emulator and directory")
	}
	h, e, err := emulatorSettings(file.Val)
	if err != nil {
		return nil, nil, nil, err
	}
	if e.Password != "" && tooOpen(eff, file.Val) {
		return nil, nil, nil, openToOthers("--vm %s: the file holds hmc-password and", file.Val)
	}
	e.NoSandbox = unsandboxed
	if _, hmc := images["hmc"]; !hmc && e.User != "" {
		return bad("--vm: " + noHMCAccount)
	}
	of := func(c string) *node.EmulatedBMC {
		path, ok := images[c]
		if !ok {
			return nil
		}
		one := *e
		one.Image = path
		if c != "hmc" {
			one.User, one.Password = "", ""
		}
		return &one
	}
	return h, of("bmc"), of("hmc"), nil
}

// imageList splits the images of --image at each comma that begins another controller's, so that a comma in a file's name
// stays in it.
func imageList(v string) []string {
	var out []string
	for part := range strings.SplitSeq(v, ",") {
		if len(out) > 0 && !strings.HasPrefix(part, "bmc=") && !strings.HasPrefix(part, "hmc=") {
			out[len(out)-1] += "," + part
			continue
		}
		out = append(out, part)
	}
	return out
}

// accountsFrom names each source of the accounts setting as a refusal names it.
var accountsFrom = map[string]string{"flag": "--accounts", "file": "accounts in the settings file"}

// accounts are the accounts the setting of that name gives, or one generated when nothing names any. The flag wins over the
// settings file.
func accounts(eff config.Effective) ([]controller.Account, bool, error) {
	v := eff["accounts"]
	if v.From == "" {
		return []controller.Account{generated()}, true, nil
	}
	from := accountsFrom[v.From]
	if v.Val == "" {
		return nil, false, exit.Usagef("%s is empty: name a file of one user:password:role per line", from)
	}
	got, err := readAccounts(v.Val)
	switch {
	case errors.Is(err, errCRLF):
		return nil, false, exit.Usagef("%s ends its lines in CR LF: write them with LF alone", from)
	case err != nil:
		return nil, false, exit.Usagef("%s names no file of one user:password:role per line, each role "+
			"Administrator, Operator or ReadOnly", from)
	case tooOpen(eff, v.Val):
		return nil, false, openToOthers("%s names %s, which", from, v.Val)
	}
	return got, false, nil
}

// families are the built-in baselines and the families of the roost the setting names, if any.
func families(v config.Value) (profile.Table, error) {
	t, err := roostdir.FamilyTable(v.Val)
	if err != nil {
		return profile.Table{}, roostRefused(err)
	}
	return t, nil
}

// roostRefused is the exit a roost that does not open or load takes.
func roostRefused(err error) error {
	if errors.Is(err, roostdir.ErrNoDir) {
		return exit.Usagef("--roost names no directory")
	}
	return refusal(exit.Policy, "--roost is refused: "+strings.TrimPrefix(err.Error(), "roost: "))
}

// refusedAs says whether err is a refusal of kind k.
func refusedAs(err error, k admission.Kind) bool {
	got, ok := admission.KindOf(err)
	return ok && got == k
}
