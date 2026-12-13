// SPDX-License-Identifier: BSD-3-Clause

package clients

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/sineferro/tyto/scenario"
)

// Row is one request of the list: its method, path and body, whether it carries If-Match with the ETag last read
// at MatchOf (its own path when empty), and the outcome it must get.
type Row struct {
	Name, Method, Path, Body string
	Match                    bool
	MatchOf                  string
	Want                     scenario.Outcome
}

// Command is one command of a consumer: one session, logged in as Login, and its rows in order.
type Command struct {
	Name  string
	Login scenario.Login
	Rows  []Row
}

// Result is what one row got: the status, the Location it named, the body, and whether the status is of the
// outcome wanted. A command whose login fails gets one result, its login's.
type Result struct {
	Command, Row string
	Status       int
	Location     string
	Body         []byte
	OK           bool
}

// sessions is the collection a login posts to.
const sessions = "/redfish/v1/SessionService/Sessions"

var (
	errReplay = errors.New("clients: the node did not answer as a Redfish service")
	errMatch  = errors.New("clients: a row carries If-Match with no read of its resource before it")
)

// Replay sends cmds to the node at base, through c, as the consumers do: each command reads the service root
// unauthenticated, logs in, sends its rows with the session's token, and logs out, whatever ends the command. A read
// and a write send If-None-Match: 1, as the consumers' helpers do, but a row that matches sends If-Match with the ETag
// its last read of the resource got. A command whose login is refused sends none of its rows.
func Replay(ctx context.Context, c *http.Client, base string, cmds []Command) ([]Result, error) {
	var out []Result
	for _, cmd := range cmds {
		res, err := command(ctx, c, base, cmd)
		out = append(out, res...)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// send is scenario.Send with the answers the replayer cannot use, an over-cap one and an unread one, as errReplay.
func send(ctx context.Context, c *http.Client, base, method, path, body string, h http.Header) (scenario.Answer, error) {
	a, err := scenario.Send(ctx, c, base, method, path, body, h)
	if errors.Is(err, scenario.ErrOverCap) || errors.Is(err, scenario.ErrUnread) {
		return scenario.Answer{}, errReplay
	}
	return a, err
}

func command(ctx context.Context, c *http.Client, base string, cmd Command) (out []Result, err error) {
	if _, err := send(ctx, c, base, "GET", "/redfish/v1/", "", nil); err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]string{"UserName": cmd.Login.User, "Password": cmd.Login.Password})
	if err != nil {
		return nil, err
	}
	login, err := send(ctx, c, base, "POST", sessions, string(body), nil)
	if err != nil {
		return nil, err
	}
	token, at := login.Head.Get("X-Auth-Token"), login.Head.Get("Location")
	if login.Status != http.StatusCreated || token == "" || at == "" {
		return []Result{{Command: cmd.Name, Row: "login", Status: login.Status, Body: login.Body}}, nil
	}
	defer func() {
		if _, e := send(ctx, c, base, "DELETE", at, "", http.Header{"X-Auth-Token": {token}}); err == nil {
			err = e
		}
	}()
	etags := map[string]string{}
	for _, r := range cmd.Rows {
		h := http.Header{"X-Auth-Token": {token}}
		switch tag := etags[cmp.Or(r.MatchOf, r.Path)]; {
		case r.Match && tag == "":
			return out, errMatch
		case r.Match:
			h.Set("If-Match", tag)
		case r.Method != http.MethodDelete:
			h.Set("If-None-Match", "1")
		}
		a, err := send(ctx, c, base, r.Method, r.Path, r.Body, h)
		if err != nil {
			return out, err
		}
		if tag := a.Head.Get("ETag"); r.Method == http.MethodGet && tag != "" {
			etags[r.Path] = tag
		}
		out = append(out, Result{Command: cmd.Name, Row: r.Name, Status: a.Status, Location: a.Head.Get("Location"),
			Body: a.Body, OK: scenario.Met(r.Want, a.Status)})
	}
	return out, nil
}
