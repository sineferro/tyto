// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/sineferro/roost/testing/testkit"
)

// shellServer is an SSH server of one account whose commands are the words the tests give it. It tells of each command it
// takes, and "stall" never ends.
func shellServer(t *testing.T) (dial func(context.Context) (net.Conn, error), took <-chan string) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	testkit.Must(t, err)
	signer, err := ssh.NewSignerFromKey(key)
	testkit.Must(t, err)
	cfg := &ssh.ServerConfig{PasswordCallback: func(m ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if m.User() == "root" && string(p) == "secret" {
			return nil, nil
		}
		return nil, errors.New("no")
	}}
	cfg.AddHostKey(signer)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	testkit.Must(t, err)
	t.Cleanup(func() { l.Close() })
	commands := make(chan string, 16)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go serveShell(conn, cfg, commands)
		}
	}()
	return func(ctx context.Context) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", l.Addr().String())
	}, commands
}

func serveShell(conn net.Conn, cfg *ssh.ServerConfig, took chan<- string) {
	defer conn.Close()
	_, channels, requests, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(requests)
	for n := range channels {
		ch, reqs, err := n.Accept()
		if err != nil {
			return
		}
		go func() {
			for r := range reqs {
				if r.Type != "exec" || len(r.Payload) < 4 {
					_ = r.Reply(false, nil)
					continue
				}
				command := string(r.Payload[4:])
				_ = r.Reply(true, nil)
				took <- command
				status := uint32(0)
				switch command {
				case "stall":
					continue
				case "drop":
					conn.Close()
					return
				case "fail":
					_, _ = io.WriteString(ch, "a secret of the BMC")
					_, _ = io.WriteString(ch.Stderr(), "another")
					status = 3
				case "full", "over":
					b := []byte(strings.Repeat("x", shellOutput))
					if command == "over" {
						b = append(b, 'y')
					}
					_, _ = ch.Write(b)
				case "cat":
					_, _ = io.Copy(ch, ch)
				}
				_, _ = ch.SendRequest("exit-status", false, binary.BigEndian.AppendUint32(nil, status))
				ch.Close()
			}
		}()
	}
}

func TestBMCShell(t *testing.T) {
	dial, took := shellServer(t)
	login := func(t *testing.T) *bmcShell {
		t.Helper()
		s, err := dialShell(t.Context(), dial, "root", "secret")
		testkit.Must(t, err)
		t.Cleanup(s.close)
		return s
	}
	t.Run("a command is given its input and returns what it wrote", func(t *testing.T) {
		got, err := login(t).run(t.Context(), "cat", []byte("one\x00two"))
		if err != nil || string(got) != "one\x00two" {
			t.Errorf("run = %q, %v", got, err)
		}
	})
	t.Run("a wrong password is refused", func(t *testing.T) {
		if _, err := dialShell(t.Context(), dial, "root", "guess"); !errors.Is(err, errShellLogin) {
			t.Errorf("dialShell = %v", err)
		}
	})
	t.Run("a command that fails says nothing of what it wrote", func(t *testing.T) {
		got, err := login(t).run(t.Context(), "fail", nil)
		if !errors.Is(err, errShellCommand) || got != nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("run = %q, %v", got, err)
		}
	})
	t.Run("output is taken to its bound and no further", func(t *testing.T) {
		s := login(t)
		got, err := s.run(t.Context(), "full", nil)
		if err != nil || len(got) != shellOutput {
			t.Errorf("at the bound: %d bytes, %v", len(got), err)
		}
		got, err = s.run(t.Context(), "over", nil)
		if !errors.Is(err, errShellOutput) || got != nil {
			t.Errorf("past it: %d bytes, %v", len(got), err)
		}
	})
	t.Run("a command that does not end is ended with its context", func(t *testing.T) {
		s := login(t)
		for len(took) > 0 {
			<-took
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { <-took; cancel() }()
		if _, err := s.run(ctx, "stall", nil); !errors.Is(err, errShellEnded) {
			t.Errorf("run = %v", err)
		}
	})
	t.Run("a login that is never answered is ended with its context", func(t *testing.T) {
		near, far := net.Pipe()
		defer far.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _, _ = far.Read(make([]byte, 1)); cancel(); _, _ = io.Copy(io.Discard, far) }()
		_, err := dialShell(ctx, func(context.Context) (net.Conn, error) { return near, nil }, "root", "secret")
		if !errors.Is(err, errShellLogin) {
			t.Errorf("dialShell = %v", err)
		}
	})
}

func TestKeptShell(t *testing.T) {
	dial, took := shellServer(t)
	kept := func(t *testing.T) *keptShell {
		t.Helper()
		k := &keptShell{dial: dial, user: "root", password: "secret"}
		t.Cleanup(k.close)
		return k
	}
	again := func(t *testing.T, k *keptShell) {
		t.Helper()
		if got, err := k.run(t.Context(), "cat", []byte("on")); err != nil || string(got) != "on" {
			t.Errorf("the command after: %q, %v", got, err)
		}
	}
	t.Run("a lost connection is told as such and the next command logs in again", func(t *testing.T) {
		k := kept(t)
		if _, err := k.run(t.Context(), "drop", nil); !errors.Is(err, errShellLost) {
			t.Errorf("run = %v", err)
		}
		again(t, k)
	})
	t.Run("a command that outlasted its context leaves the next one a login", func(t *testing.T) {
		k := kept(t)
		for len(took) > 0 {
			<-took
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { <-took; cancel() }()
		if _, err := k.run(ctx, "stall", nil); !errors.Is(err, errShellEnded) {
			t.Errorf("run = %v", err)
		}
		again(t, k)
	})
	t.Run("a command that failed keeps the login", func(t *testing.T) {
		k := kept(t)
		again(t, k)
		had := k.sh
		if _, err := k.run(t.Context(), "fail", nil); !errors.Is(err, errShellCommand) || k.sh != had {
			t.Errorf("run = %v, the login kept %t", err, k.sh == had)
		}
	})
}

func FuzzShellReadings(f *testing.F) {
	const of = "xyz.openbmc_project.Software.Activation.Activations."
	for _, seed := range []string{"/a/networks/1/endpoints/9 ay 2 0 1\n", "/xyz/openbmc_project/software/a;reboot\n",
		"/xyz/openbmc_project/software/12ab_3\n", "s \"" + of + "Active\"\n", "ay -1", "",
		objects(record("14", `"0x40"`, `{"data":"a.b.CPLD"}`, `{"data":40981}`))} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, p := range softwarePaths(b) {
			if strings.Trim(strings.TrimPrefix(p, "/xyz/openbmc_project/software/"),
				"_0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" ||
				!strings.HasPrefix(p, "/xyz/openbmc_project/software/") {
				t.Errorf("a path that is not safe for the shell: %q", p)
			}
		}
		endpointOfType(b, 1)
		for _, u := range updatersAt(b, 14, 0x40) {
			if u.compatible == "" || len(u.compatible) > 255 || u.iana == 0 {
				t.Errorf("updatersAt(%q) gave %+v", b, u)
			}
		}
		if a := activationOf(b); a != "" && !strings.HasSuffix(strings.TrimSuffix(string(b), "\n"), "."+a+"\"") {
			t.Errorf("activationOf(%q) = %q", b, a)
		}
	})
}

// record is an object of entity-manager's with a part and its firmware information.
func record(bus, address, compatible, iana string) string {
	return `{"org.freedesktop.DBus.Peer":{},"c.CPLD":{"Address":{"type":"t","data":` + address +
		`},"Bus":{"type":"t","data":` + bus +
		`}},"c.CPLD.FirmwareInfo":{"CompatibleHardware":` + compatible + `,"VendorIANA":` + iana + `}}`
}

// objects is busctl's answer with these objects.
func objects(of ...string) string {
	for i, o := range of {
		of[i] = fmt.Sprintf(`"/inventory/%d":%s`, i, o)
	}
	return `{"type":"a{oa{sa{sv}}}","data":[{` + strings.Join(of, ",") + `}]}`
}

func TestBMCShellReadings(t *testing.T) {
	t.Run("an endpoint of a message type", func(t *testing.T) {
		for listing, want := range map[string]bool{
			"/a/networks/1/endpoints/8 ay 1 0\n/a/networks/1/endpoints/9 ay 2 0 1\n": true,
			"/a/networks/1/endpoints/9 ay 1 1\n":                                     true,
			"/a/networks/1/endpoints/8 ay 2 0 1\n":                                   false, // the BMC's own
			"/a/networks/1/endpoints/8 ay 1 0\n":                                     false,
			"/a/networks/1/endpoints/1 ay 1 5\n":                                     false, // the count is no type
			"/a/networks/1/endpoints/9 ay 2 0\n":                                     false, // cut short
			"/a/networks/1/endpoints/9 s \"1\"\n":                                    false,
			"":                                                                       false,
		} {
			if got := endpointOfType([]byte(listing), 1); got != want {
				t.Errorf("endpointOfType(%q) = %t", listing, got)
			}
		}
	})
	t.Run("the software objects of a tree", func(t *testing.T) {
		const tree = "/xyz\n/xyz/openbmc_project/software\n/xyz/openbmc_project/software/12ab_3\n" +
			"/xyz/openbmc_project/software/a;reboot\n/xyz/openbmc_project/software/$(x)\n/xyz/openbmc_project/software/b/c\n" +
			"  /xyz/openbmc_project/software/d  \n;reboot;/xyz/openbmc_project/software/e\n"
		want := []string{"/xyz/openbmc_project/software/12ab_3", "/xyz/openbmc_project/software/d"}
		if got := softwarePaths([]byte(tree)); !slices.Equal(got, want) {
			t.Errorf("softwarePaths = %q", got)
		}
	})
	t.Run("the updater records of the part at a bus and address", func(t *testing.T) {
		const compatible, iana = `{"type":"s","data":"a.b.CPLD"}`, `{"type":"t","data":40981}`
		one := []updater{{"a.b.CPLD", 40981}}
		good := record("14", "64", compatible, iana)
		for _, c := range []struct {
			what, answer string
			want         []updater
		}{
			{"numbers", objects(good), one},
			{"texts of numbers", objects(record(`"14"`, `"0x40"`, compatible, iana)), one},
			{"one record at two objects", objects(good, good), one},
			{"different records", objects(record("14", "64", `{"data":"b"}`, `{"data":1}`),
				record("14", "64", `{"data":"a"}`, `{"data":2}`), record("14", "64", `{"data":"a"}`, `{"data":1}`)),
				[]updater{{"a", 1}, {"a", 2}, {"b", 1}}},
			{"another bus", objects(record("13", "64", compatible, iana)), nil},
			{"another address", objects(record("14", "65", compatible, iana)), nil},
			{"no name", objects(record("14", "64", `{"data":""}`, iana)), nil},
			{"a number for a name", objects(record("14", "64", `{"data":7}`, iana)), nil},
			{"the number 0", objects(record("14", "64", compatible, `{"data":0}`)), nil},
			{"a number that is too large", objects(record("14", "64", compatible, `{"data":4294967296}`)), nil},
			{"a value that is null", objects(record("14", "64", compatible, `null`)), nil},
			{"no firmware information", objects(`{"c.CPLD":{"Bus":{"data":14},"Address":{"data":64}}}`), nil},
			{"firmware information alone", objects(`{"c.CPLD.FirmwareInfo":{"CompatibleHardware":` + compatible +
				`,"VendorIANA":` + iana + `}}`), nil},
			{"an answer that is cut off", objects(good)[:100], nil},
			{"nothing", "", nil},
		} {
			if got := updatersAt([]byte(c.answer), 14, 0x40); !slices.Equal(got, c.want) {
				t.Errorf("%s: updatersAt(%q) = %+v, want %+v", c.what, c.answer, got, c.want)
			}
		}
	})
	t.Run("an activation", func(t *testing.T) {
		const of = "xyz.openbmc_project.Software.Activation.Activations."
		for value, want := range map[string]string{
			"s \"" + of + "Active\"\n": "Active",
			"s \"" + of + "Ready\"\n":  "Ready",
			"s \"Active\"\n":           "",
			"b true\n":                 "",
			"":                         "",
		} {
			if got := activationOf([]byte(value)); got != want {
				t.Errorf("activationOf(%q) = %q", value, got)
			}
		}
	})
}
