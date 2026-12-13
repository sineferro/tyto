// SPDX-License-Identifier: BSD-3-Clause

package clients

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/stmcginnis/gofish"
	"github.com/stmcginnis/gofish/schemas"

	"github.com/sineferro/tyto/scenario"
)

var (
	errGofishUsage = errors.New("clients: a gofish call with words it does not read")
	errGofishCall  = errors.New("clients: a gofish call names no service, no login or token, or an authentication it lacks")
)

// Gofish is the gofish library as a client, run in this process: each run makes its own connection and ends it. It reads
// a verb and its operands, each operand a path the scenario names, so that a case drives the library's own request logic
// against objects fetched by path, never a walk of a collection:
//
//	get <path>                           the body
//	reset <system> <ResetType>           ComputerSystem.Reset, refused before sending a type the system does not allow
//	boot <system> <Enabled> <Target> [<Mode>]
//	insert <slot>                        InsertMedia, with the image and protocol as the call's data
//	eject <slot>
//
// It exits 0 when the call was made, and 1 when it was refused by the service or by the library, and reports the status
// of a service's refusal. A call it cannot read is an error of the harness. What a service said in a refusal is never
// quoted.
type Gofish struct{}

// arity is what each verb takes: its operands, and whether it takes the call's data.
var arity = map[string]struct {
	min, max int
	data     bool
}{
	"get":    {1, 1, false},
	"reset":  {2, 2, false},
	"boot":   {3, 4, false},
	"insert": {1, 1, true},
	"eject":  {1, 1, false},
}

// words reads a run: the call's data, which only an insert takes, then a verb and its operands. The data is read here,
// strictly, so that data the client cannot read is the harness's error and never a refusal, and nothing is sent for it.
func words(raw string, args []string) (data *schemas.VirtualMediaInsertMediaParameters, verb string, operands []string,
	err error) {
	if raw != "" {
		data = new(schemas.VirtualMediaInsertMediaParameters)
		d := json.NewDecoder(strings.NewReader(raw))
		d.DisallowUnknownFields()
		if d.Decode(data) != nil || d.More() {
			return nil, "", nil, errGofishUsage
		}
	}
	if len(args) == 0 {
		return nil, "", nil, errGofishUsage
	}
	want, ok := arity[args[0]]
	if !ok || len(args)-1 < want.min || len(args)-1 > want.max || data != nil && !want.data || data == nil && want.data {
		return nil, "", nil, errGofishUsage
	}
	return data, args[0], args[1:], nil
}

// Run runs the call as c says, with args.
func (Gofish) Run(ctx context.Context, c scenario.Call, args ...string) (scenario.Ran, error) {
	data, verb, operands, err := words(c.Data, args)
	if err != nil {
		return scenario.Ran{}, err
	}
	cfg := gofish.ClientConfig{Endpoint: "https://" + c.Addr, NoModifyTransport: true}
	switch {
	case c.Addr == "":
		return scenario.Ran{}, errGofishCall
	case c.Token != "":
		cfg.Session = &gofish.Session{Token: c.Token}
	case c.Login.User != "" && (c.Auth == "Basic" || c.Auth == "Session"):
		cfg.Username, cfg.Password, cfg.BasicAuth = c.Login.User, c.Login.Password, c.Auth == "Basic"
	default:
		return scenario.Ran{}, errGofishCall
	}
	//nolint:gosec // the node under test presents its own certificate
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	cfg.HTTPClient = &http.Client{Transport: tr}
	defer tr.CloseIdleConnections()
	out, cut, err := do(ctx, cfg, c.Auth == "Session" && c.Token == "", verb, operands, data)
	if ctx.Err() != nil {
		return scenario.Ran{}, ctx.Err()
	}
	ran := scenario.Ran{Out: out, Cut: cut}
	if err != nil {
		var refused *schemas.Error
		if errors.As(err, &refused) {
			ran.Status = refused.HTTPReturnedStatusCode
		}
		ran.Exit, ran.Err = 1, []byte("the call was refused\n")
		if verb != "get" {
			ran.Out = []byte(`{"ok":false}`)
		}
	}
	return ran, nil
}

// do makes one call. A session the call opened is closed on every path out of it, a panic's included.
func do(ctx context.Context, cfg gofish.ClientConfig, closes bool, verb string, operands []string,
	data *schemas.VirtualMediaInsertMediaParameters) ([]byte, bool, error) {
	api, err := gofish.ConnectContext(ctx, cfg)
	if err != nil {
		return nil, false, err
	}
	if closes {
		defer api.Logout()
	}
	switch verb {
	case "get":
		resp, err := api.Get(operands[0])
		if err != nil {
			return nil, false, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxRan+1))
		return body[:min(len(body), maxRan)], len(body) > maxRan, err
	case "reset":
		sys, err := schemas.GetComputerSystem(api, operands[0])
		if err == nil {
			_, err = sys.Reset(schemas.ResetType(operands[1]))
		}
		return done(err)
	case "boot":
		sys, err := schemas.GetComputerSystem(api, operands[0])
		if err == nil {
			b := &schemas.Boot{BootSourceOverrideEnabled: schemas.BootSourceOverrideEnabled(operands[1]),
				BootSourceOverrideTarget: schemas.BootSource(operands[2])}
			if len(operands) > 3 {
				b.BootSourceOverrideMode = schemas.BootSourceOverrideMode(operands[3])
			}
			err = sys.SetBoot(b)
		}
		return done(err)
	case "insert":
		slot, err := schemas.GetVirtualMedia(api, operands[0])
		if err == nil {
			_, err = slot.InsertMedia(data)
		}
		return done(err)
	default:
		slot, err := schemas.GetVirtualMedia(api, operands[0])
		if err == nil {
			_, err = slot.EjectMedia()
		}
		return done(err)
	}
}

// done is what an act prints: whether it was done.
func done(err error) ([]byte, bool, error) {
	if err != nil {
		return nil, false, err
	}
	return []byte(`{"ok":true}`), false, nil
}
