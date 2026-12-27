// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// closedRule leads the one port that is left of the address to where no program can listen, as nothing is below a file.
const closedRule = ",guestfwd=tcp:169.254.169.254:9-connect:/dev/null/closed"

// says is a service that answers each request with words.
func says(words string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, words) })
}

// backends are the networks of the process's cards.
func backends(f *fake) []string {
	var out []string
	for i, a := range f.Args {
		if a == "-netdev" {
			out = append(out, f.Args[i+1])
		}
	}
	return out
}

func TestMetadataRules(t *testing.T) {
	dir := t.TempDir()
	const own = "user,id=net0,ipv6=off"
	for name, c := range map[string]struct {
		n    Network
		want string
	}{
		"left out, the address is closed":      {Network{}, own + closedRule},
		"with a directory served, closed too":  {Network{TFTP: "/srv"}, own + ",tftp=/srv" + closedRule},
		"open, there is no rule":               {Network{Metadata: MetadataOpen}, own},
		"a service of the user's own is there": {Network{Metadata: "127.0.0.1:80"}, own + serviceRule("/v/metadata0.sock")},
		"one at a unix socket is, by its path": {Network{Metadata: "unix:/r/m,n"}, own + serviceRule("/r/m,,n")},
		"the setup is there":                   {Network{Setup: dir}, own + serviceRule("/v/metadata0.sock")},
		"a network that leads nowhere has none": {Network{Nowhere: true},
			"user,id=net0,ipv6=off,restrict=on"},
		"a tap has none": {Network{Tap: "tap3"}, "tap,id=net0,ifname=tap3,script=no,downscript=no"},
		"a cable has none": {Network{Socket: "/r/a", Peer: "/r/b"},
			"dgram,id=net0,local.type=unix,local.path=/r/a,remote.type=unix,remote.path=/r/b"},
	} {
		if got := networkArgs(cards(1), &c.n, "/v", true); got[1] != c.want {
			t.Errorf("%s: %q, want %q", name, got[1], c.want)
		}
	}
	cs := cards(3)
	cs[1].Network, cs[2].Network = &Network{}, &Network{Metadata: "127.0.0.1:80"}
	got := networkArgs(cs, &Network{}, "/v", true)
	if !strings.HasSuffix(got[1], closedRule) || !strings.HasSuffix(got[5], closedRule) ||
		!strings.HasSuffix(got[9], serviceRule("/v/metadata2.sock")) {
		t.Errorf("three cards: %q", got)
	}
}

func serviceRule(socket string) string { return ",guestfwd=tcp:169.254.169.254:80-connect:" + socket }

func TestMetadataCheck(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		name string
		n    Network
		ok   bool
	}{
		{"open", Network{Metadata: MetadataOpen}, true},
		{"a socket", Network{Metadata: "unix:/r/m%n"}, true},
		{"a host and port", Network{Metadata: "metadata.example:8080"}, true},
		{"an IPv6 host and port", Network{Metadata: "[::1]:8080"}, true},
		{"beside a boot file", Network{TFTP: dir, Bootfile: "b", Metadata: "127.0.0.1:80"}, true},
		{"a word", Network{Metadata: "closed"}, false},
		{"an http address", Network{Metadata: "http://127.0.0.1:80"}, false},
		{"a port that is none", Network{Metadata: "127.0.0.1:0"}, false},
		{"a port past the last", Network{Metadata: "127.0.0.1:65536"}, false},
		{"a port of no host", Network{Metadata: ":80"}, false},
		{"a socket by no whole path", Network{Metadata: "unix:m"}, false},
		{"a socket's path that is too long", Network{Metadata: "unix:/" + strings.Repeat("a", maxSocket)}, false},
		{"a setup", Network{Setup: dir}, true},
		{"a setup that is not there", Network{Setup: filepath.Join(dir, "absent")}, false},
		{"a setup beside a service", Network{Setup: dir, Metadata: "127.0.0.1:80"}, false},
		{"a setup on a tap", Network{Setup: dir, Tap: "tap0"}, false},
		{"a setup on a cable", Network{Setup: dir, Socket: "/r/a", Peer: "/r/b"}, false},
		{"a setup that leads nowhere", Network{Setup: dir, Nowhere: true}, false},
		{"a tap that is open", Network{Metadata: MetadataOpen, Tap: "tap0"}, false},
		{"a cable that is open", Network{Metadata: MetadataOpen, Socket: "/r/a", Peer: "/r/b"}, false},
	} {
		if err := c.n.Check(); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrSettings) {
			t.Errorf("%s: %v, want ok = %v", c.name, err, c.ok)
		}
	}
	n := Network{Metadata: "unix:/r/m%n"}.For(7)
	if n.Metadata != "unix:/r/m7" {
		t.Errorf("for node 7: %q", n.Metadata)
	}
}

// opened is a VM of c with r's program, and what it warned of.
func (r *rig) opened(c Config) (v *VM, warned []string, err error) {
	c.Warn = func(words string) { warned = append(warned, words) }
	v, err = Open(r.settings(), c)
	if err == nil {
		r.t.Cleanup(v.Close)
	}
	return v, warned, err
}

func TestMetadataAsked(t *testing.T) {
	dir := t.TempDir()
	layout := invented(t, "40:02.0 root 060400")
	for name, c := range map[string]struct {
		network     *Network
		able, asked bool
		warns       int
		err         error
		rule        string // at the end of the card's network
	}{
		"a program that can closes it":           {&Network{}, true, true, 0, nil, closedRule},
		"one that cannot runs, and says so once": {&Network{}, false, true, 1, nil, ",ipv6=off"},
		"one that cannot: no service":            {&Network{Metadata: "127.0.0.1:80"}, false, true, 0, ErrNoMetadata, ""},
		"nor a setup":                            {&Network{Setup: dir}, false, true, 0, ErrNoMetadata, ""},
		"what is open needs none that can":       {&Network{Metadata: MetadataOpen}, false, false, 0, nil, ",ipv6=off"},
		"nor does a card that leads nowhere":     {nil, false, false, 0, nil, ",restrict=on"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			if !c.able {
				r.configure(fakeConf{Refuse: "netdev_add"})
			}
			conf := r.config()
			conf.Network, conf.Setup, conf.PCI = c.network, says(""), layout // with which the settings are proved twice
			v, warned, err := r.opened(conf)
			if !errors.Is(err, c.err) || c.err != nil && err == nil || len(warned) != c.warns {
				t.Fatalf("Open = %v, warned %q; want %v and %d", err, warned, c.err, c.warns)
			}
			if c.warns != 0 && !strings.Contains(warned[0], "169.254.169.254") {
				t.Errorf("warned %q", warned)
			}
			proof := r.next()
			<-proof.Gone
			if got := slices.ContainsFunc(proof.SyncFull(), func(s string) bool {
				return strings.HasPrefix(s, "netdev_add") && strings.Contains(s, strings.TrimPrefix(closedRule, ",guestfwd="))
			}); got != c.asked {
				t.Errorf("asked = %v, want %v", got, c.asked)
			}
			if err != nil {
				return
			}
			r.next()
			if got := backends(r.start(v, 1)); len(got) != 1 || !strings.HasSuffix(got[0], c.rule) {
				t.Errorf("the card is on %q, want %q at its end", got, c.rule)
			}
		})
	}
	t.Run("a setup with nothing to serve it, and two, are refused", func(t *testing.T) {
		r := newRig(t)
		conf := r.config()
		conf.Network = &Network{Setup: dir}
		if _, _, err := r.opened(conf); !errors.Is(err, ErrSettings) {
			t.Errorf("without a service: %v", err)
		}
		conf.Setup, conf.Network, conf.Cards = says(""), nil, cards(2)
		conf.Cards[0].Network, conf.Cards[1].Network = &Network{Setup: dir}, &Network{Setup: dir}
		if _, _, err := r.opened(conf); !errors.Is(err, ErrSettings) {
			t.Errorf("two: %v", err)
		}
	})
	t.Run("a directory with no room for the socket is refused where there is a service", func(t *testing.T) {
		r := newRig(t)
		conf := r.config()
		conf.Directory = filepath.Join(r.root, strings.Repeat("a", maxSocket-len(r.root)-len("//metadata0.sock")+1))
		conf.Network = &Network{Setup: dir}
		conf.Setup = says("")
		if _, _, err := r.opened(conf); !errors.Is(err, ErrLongDirectory) {
			t.Errorf("Open = %v", err)
		}
		conf.Network = &Network{Metadata: "unix:/r/m"}
		if _, _, err := r.opened(conf); err != nil {
			t.Errorf("with a service at a socket of its own: %v", err)
		}
	})
	t.Run("a socket that cannot be made ends the opening, which leaves nothing", func(t *testing.T) {
		r := newRig(t)
		conf := r.config()
		conf.Cards, conf.Setup = cards(2), says("")
		conf.Cards[0].Network, conf.Cards[1].Network = &Network{Setup: dir}, &Network{Metadata: "127.0.0.1:80"}
		inTheWay := filepath.Join(r.dir, "metadata1.sock")
		must(t, os.MkdirAll(filepath.Join(inTheWay, "x"), 0o700))
		_, _, err := r.opened(conf)
		if e, ok := errors.AsType[*SocketError](err); !ok || e.Path != inTheWay {
			t.Errorf("Open = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(r.dir, "metadata0.sock")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the other card's socket: %v", err)
		}
		must(t, os.RemoveAll(inTheWay))
		if _, _, err := r.opened(conf); err != nil {
			t.Errorf("opened again: %v", err)
		}
	})
}

// What a card has at the address answers at a socket of the VM's, its owner's alone, from before a guest runs until the VM
// closes, in place of one that a run which was killed left.
func TestMetadataServed(t *testing.T) {
	r := newRig(t)
	service := httptest.NewServer(says("mine"))
	t.Cleanup(service.Close)
	conf := r.config()
	conf.Cards, conf.Setup = cards(4), says("the setup")
	conf.Network = &Network{}
	conf.Cards[1].Network, conf.Cards[2].Network, conf.Cards[3].Network = &Network{Setup: t.TempDir()},
		&Network{Metadata: strings.TrimPrefix(service.URL, "http://")}, &Network{Metadata: "unix:" + filepath.Join(r.root, "own")}
	at := func(card string) string { return filepath.Join(r.dir, "metadata"+card+".sock") }
	must(t, os.Mkdir(r.dir, 0o755)) //nolint:gosec // as a user may have made it
	old, err := net.ListenUnix("unix", &net.UnixAddr{Name: at("1"), Net: "unix"})
	must(t, err)
	old.SetUnlinkOnClose(false)
	must(t, old.Close())

	v, _, err := r.opened(conf)
	must(t, err)
	r.next()
	f := r.start(v, 1)
	if got := backends(f); !strings.HasSuffix(got[1], serviceRule(quote(at("1")))) ||
		!strings.HasSuffix(got[2], serviceRule(quote(at("2")))) {
		t.Errorf("the cards are on %q", got)
	}
	for card, want := range map[string]string{"1": "the setup", "2": "mine"} {
		if fi, err := os.Lstat(at(card)); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("the socket of card %s: %v, %v", card, fi, err)
		}
		idle, err := net.Dial("unix", at(card)) // one that asks nothing holds no other up, nor Close
		must(t, err)
		defer idle.Close()
		if got := asks(t, at(card)); got != want {
			t.Errorf("card %s is answered %q, want %q", card, got, want)
		}
	}
	v.Close()
	left, err := filepath.Glob(filepath.Join(r.dir, "metadata*"))
	if err != nil || len(left) != 0 {
		t.Errorf("Close left %q, %v", left, err)
	}
}

// asks is what the service at the socket path answers a guest.
func asks(t *testing.T, path string) string {
	t.Helper()
	conn, err := net.Dial("unix", path)
	must(t, err)
	defer conn.Close()
	_, err = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	must(t, err)
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	must(t, err)
	b, err := io.ReadAll(res.Body)
	must(t, err)
	return string(b)
}
