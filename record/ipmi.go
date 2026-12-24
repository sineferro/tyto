// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
)

const (
	// maxShimArgs and maxShimBytes bound the arguments the shim logs and passes on.
	maxShimArgs  = 1024
	maxShimBytes = 64 << 10
	// maxShimVerbs is the most sub-command words a call logs.
	maxShimVerbs = 8
	// shimValued and shimBare are ipmitool's options that take a value and those that do not.
	shimValued = "IHdPfUpCLAtTmzSlbBekyOoRN"
	shimBare   = "46hVvcgsEKYaZ"
)

// shimWords are the words of ipmitool's sub-commands as its manual lists them, but for the commands named for a
// vendor, which are not named here: a call to one logs no words. No value of a call is among them unless it is
// also a keyword.
var shimWords = map[string]bool{}

// shimStops are the sub-commands whose arguments are a key, a file or other values: nothing after them is logged.
// They are the manual's commands that take one.
var shimStops = map[string]bool{
	"user set password": true, "user set name": true, "user test": true, "lan set": true, "lan6 set": true,
	"channel setkg hex": true, "channel setkg plain": true, "exec": true, "sel save": true, "sel writeraw": true,
	"sel readraw": true, "sdr dump": true, "fru write": true, "fru read": true, "fru edit": true, "hpm upgrade": true,
	"fwum upgrade": true, "sol set": true, "set": true,
}

// shimNext are the sub-commands after which only the given words may follow: the form of a key, never the key.
var shimNext = map[string]map[string]bool{"channel setkg": {"hex": true, "plain": true}}

func init() {
	for _, w := range strings.Fields(`raw i2c spd lan lan6 chassis power event mc bmc sdr sensor fru gendev sel pef sol
		tsol isol user channel session picmg fwum firewall shell exec set hpm ekanalyzer ime
		vita dcmi nm print info status list elist get on off cycle reset soft diag up down policy identify bootdev
		bootparam selftest restart_cause poh watchdog guid getenables setenables cold warm password name enable disable
		priv summary test setaccess getaccess authcap getciphers setkg plain hex activate deactivate payload time clear
		save add delete writeraw readraw entity type dump thresh alert stats mode ipaddr netmask macaddr defgw ipsrc
		access auth arp snmp vlan shared with failover all nics dedicated edit write read upgrade compare rollback`) {
		shimWords[w] = true
	}
}

// shimLine is what a call logs: its sub-command words and its option names, read as ipmitool's getopt reads them,
// options anywhere before a "--" and a value either attached or the next argument. An unknown option ends the line
// with no words, since what follows it cannot be told from a value.
func shimLine(args []string) (verbs, options []string) {
	verbs, options = []string{}, []string{}
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' {
			pos = append(pos, a)
			continue
		}
		for j := 1; j < len(a); j++ {
			c := a[j]
			name := "-?"
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
				name = "-" + string(c)
			}
			switch {
			case strings.IndexByte(shimValued, c) >= 0:
				options = append(options, name)
				if j == len(a)-1 {
					i++
				}
				j = len(a)
			case strings.IndexByte(shimBare, c) >= 0:
				options = append(options, name)
			default:
				return []string{}, append(options, name)
			}
		}
	}
	for _, p := range pos {
		if next := shimNext[strings.Join(verbs, " ")]; len(verbs) == maxShimVerbs || !shimWords[p] || next != nil && !next[p] {
			break
		}
		verbs = append(verbs, p)
		if shimStops[strings.Join(verbs, " ")] {
			break
		}
	}
	return verbs, options
}

// ShimFlags are the record ipmi command's.
var ShimFlags = []config.Flag{
	{Name: "log", Help: "the file each call is logged to; required"},
	{Name: "ipmitool", Default: "ipmitool", Help: "the ipmitool to run"},
}

// Shim is the record ipmi command, given the flags set, by name, and ipmitool's arguments.
func Shim(env Env, set map[string]string, args []string) error {
	log, tool := set["log"], config.Setting(ShimFlags, set, "ipmitool")
	total := 0
	for _, a := range args {
		total += len(a)
	}
	if log == "" {
		return exit.Usagef("--log is required")
	}
	if len(args) > maxShimArgs || total > maxShimBytes {
		return exit.Usagef("the arguments are at most 1024 and 64 KiB")
	}
	path, err := exec.LookPath(tool)
	if err != nil {
		return exit.Usagef("--ipmitool names no program that can be run")
	}
	verbs, options := shimLine(args)
	line, err := json.Marshal(struct {
		Verbs   []string `json:"verbs"`
		Options []string `json:"options"`
	}{verbs, options})
	if err != nil {
		return err
	}
	if err := appendPrivate(log, append(line, '\n')); err != nil {
		return exit.Usagef("the log cannot be written: a private regular file, made 0600 when new")
	}
	x := exec.Command(path, args...) //nolint:gosec // running the ipmitool the operator names, as given, is the shim's job
	x.Stdin, x.Stdout, x.Stderr = env.Stdin, env.Stdout, env.Stderr
	err = x.Run()
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
		// A program killed by a signal exits as a shell reports it, 128 and the signal's number.
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			fmt.Fprintf(env.Stderr, "%s record ipmi: ipmitool was killed by signal %d\n", env.Program.Name, int(ws.Signal()))
			return exit.Child(128+int(ws.Signal()), errors.New("ipmitool was killed by a signal"))
		}
		return exit.Child(ee.ExitCode(), errors.New("ipmitool failed"))
	}
	if err != nil {
		return exit.Usagef("ipmitool cannot be run")
	}
	return nil
}

// appendPrivate appends data to the file at path, made 0600 when new; a link, or a file others may read, is refused.
func appendPrivate(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err == nil && (!info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0) {
		err = errors.New("record: the log is not a private file")
	}
	if err == nil {
		_, err = f.Write(data)
	}
	return errors.Join(err, f.Close())
}
