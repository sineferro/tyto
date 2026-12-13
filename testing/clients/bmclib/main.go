// SPDX-License-Identifier: BSD-3-Clause

// Command bmclib runs one call of bmclib's generic Redfish provider, as Rufio makes it, against the service its arguments
// name, and prints the outcome as one JSON line. It exists so that tyto's tests can drive bmclib without linking it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"slices"
	"time"

	"github.com/bmc-toolbox/bmclib/v2"
	"github.com/bmc-toolbox/bmclib/v2/providers/redfish"
	"github.com/go-logr/logr"
	"github.com/stmcginnis/gofish/schemas"
)

// maxLogin bounds the login file.
const maxLogin = 4 << 10

// result is what a run prints. Status is that of the service's refusal that failed the call, or 0 where bmclib refused
// it before any service did.
type result struct {
	OK     bool   `json:"ok"`
	State  string `json:"state,omitempty"`
	Status int    `json:"status"`
}

func main() { os.Exit(run(os.Args[1:], os.Stdout)) }

// run makes the call the arguments name and returns the exit status: 0 when it worked, 1 when bmclib or the service
// refused it, 2 when the arguments or the login are not ones it reads. It says nothing of what the service said.
func run(args []string, out io.Writer) int {
	req, err := parse(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "usage")
		return 2
	}
	user, pass, err := readLogin(req.login)
	if err != nil {
		fmt.Fprintln(os.Stderr, "login")
		return 2
	}
	host, port, _ := net.SplitHostPort(req.addr)
	client := bmclib.NewClient(host, user, pass, bmclib.WithRedfishPort(port), bmclib.WithRedfishUseBasicAuth(req.basic),
		bmclib.WithRedfishSystemName(req.system), bmclib.WithLogger(logr.Discard()))
	// Rufio lets every provider try; tyto serves Redfish alone, and no other provider may probe it.
	client.Registry.Drivers = client.Registry.For(redfish.ProviderName)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var res result
	if err = client.Open(ctx); err == nil {
		defer client.Close(ctx)
		res.State, err = invoke(ctx, client, req)
	}
	res.OK = err == nil
	res.Status = refusal(err)
	_ = json.NewEncoder(out).Encode(res)
	if !res.OK {
		fmt.Fprintln(os.Stderr, "refused")
		return 1
	}
	return 0
}

// invoke makes the call, and returns what it read of the power, for a read of the power.
func invoke(ctx context.Context, c *bmclib.Client, req request) (state string, err error) {
	v := req.verb
	ok := true
	switch {
	case v[0] == "power" && v[1] == "get":
		state, err = c.GetPowerState(ctx)
	case v[0] == "power":
		ok, err = c.SetPowerState(ctx, v[2])
	case v[0] == "boot":
		ok, err = c.SetBootDevice(ctx, v[2], slices.Contains(v[3:], "persistent"), slices.Contains(v[3:], "efi"))
	default:
		ok, err = c.SetVirtualMedia(ctx, v[2], req.url)
	}
	if err == nil && !ok {
		err = errNotDone
	}
	return state, err
}

var errNotDone = errors.New("not done")

// refusal is the status of the service's answer that err carries, where a member of a collection failed too, or 0.
func refusal(err error) int {
	var answer *schemas.Error
	if errors.As(err, &answer) {
		return answer.HTTPReturnedStatusCode
	}
	var members *schemas.CollectionError
	if errors.As(err, &members) {
		for _, link := range slices.Sorted(maps.Keys(members.Failures)) {
			if errors.As(members.Failures[link], &answer) {
				return answer.HTTPReturnedStatusCode
			}
		}
	}
	return 0
}

// readLogin reads the login file, which only its user may read.
func readLogin(name string) (user, pass string, err error) {
	f, err := os.Open(name)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 || fi.Size() > maxLogin {
		return "", "", fmt.Errorf("login")
	}
	var in struct{ User, Password string }
	d := json.NewDecoder(f)
	if err := d.Decode(&in); err != nil || d.More() || in.User == "" {
		return "", "", fmt.Errorf("login")
	}
	return in.User, in.Password, nil
}
