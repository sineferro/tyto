// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/platform"
)

// patience is how long an interface's answer is waited for once the firmware took the request. A firmware under load was
// seen to take 10 to 40 s to answer over its network service, and one as slow on its host interface is no silent one.
const patience = time.Minute

// kcsChannels is how many KCS channels the emulated SoCs have; the emulator refuses those of one that has fewer.
const kcsChannels = 4

var askOver = (*emulated.Controller).AskOver

var getDeviceID = emulated.Request{NetFn: 6, Cmd: 1}

// Inband is what the firmware's in-band interfaces did with a request for the device id, asked once the service answered.
type Inband struct {
	Not      string    // why nothing was asked; empty where Channels holds what was
	Channels []Channel // the KCS channels in order, then the SSIF
	// Restarted says that the firmware restarted after its service first answered and before the asks ended.
	Restarted bool
}

// Channel is what one interface did, in a fixed phrase: nothing the firmware wrote is in it but a completion code.
type Channel struct {
	Name, Said string
}

func askInband(ctx context.Context, cfg Config, c *emulated.Controller, s *sink, rec *platform.Recipe, lost bool) Inband {
	s.mu.Lock()
	up := s.p.seen[StageRedfish]
	s.mu.Unlock()
	until := s.start.Add(cfg.Within)
	switch {
	case ctx.Err() != nil:
		return Inband{Not: "the run was interrupted"}
	case lost:
		return Inband{Not: "the emulator ended"}
	case !up:
		return Inband{Not: "the service did not answer"}
	case !until.After(cfg.Clock.Now()):
		return Inband{Not: "the bound passed"}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var bounded atomic.Bool
	defer cfg.Clock.AfterFuncAt(until, func() { bounded.Store(true); cancel() }).Stop()
	why := func() string {
		if bounded.Load() {
			return "the bound passed"
		}
		return "the run was interrupted"
	}
	var in Inband
	for kcs := 1; kcs <= kcsChannels; kcs++ {
		in.ask(ctx, c, kcs, "kcs "+strconv.Itoa(kcs), cfg, why)
	}
	if rec.SSIF == nil {
		in.Channels = append(in.Channels, Channel{"ssif", "not wired: the emulation file names none"})
	} else {
		in.ask(ctx, c, 0, "ssif", cfg, why)
	}
	return in
}

func (in *Inband) ask(ctx context.Context, c *emulated.Controller, kcs int, name string, cfg Config, why func() string) {
	if ctx.Err() != nil {
		in.Channels = append(in.Channels, Channel{name, "not asked: " + why()})
		return
	}
	at := cfg.Clock.Now()
	reply, err := askOver(c, ctx, kcs, patience, getDeviceID)
	took := cfg.Clock.Now().Sub(at).Seconds()
	in.Channels = append(in.Channels, Channel{name, said(err, reply, took, ctx, why)})
}

func said(err error, reply emulated.Reply, took float64, ctx context.Context, why func() string) string {
	switch {
	case err == nil:
		return fmt.Sprintf("answered in %.1fs, completion code 0x%02x", took, reply.Code)
	case ctx.Err() != nil:
		return "not asked to its end: " + why()
	case errors.Is(err, emulated.ErrUntaken):
		return fmt.Sprintf("took no byte of the request, in %.1fs", took)
	case errors.Is(err, emulated.ErrStalled):
		return fmt.Sprintf("took the request, no answer within %.1fs", took)
	case errors.Is(err, emulated.ErrNoKCS):
		return "not wired: the emulator has no such channel"
	case errors.Is(err, emulated.ErrNoSSIF):
		return "refused"
	case errors.Is(err, emulated.ErrBadAnswer):
		return "an answer that breaks the interface's rules"
	case errors.Is(err, emulated.ErrRestarted):
		return "the firmware restarted before it answered"
	}
	return "no firmware ran to take it"
}

const (
	inbandAsked     = "in-band interfaces, asked for the device id once the service answered"
	inbandRestarted = "the firmware restarted after its service first answered, so these asks fell in a restart: " +
		"their results say nothing about the channels"
)

func (in Inband) write(w io.Writer) {
	if in.Not != "" {
		fmt.Fprintf(w, "in-band interfaces: not asked: %s\n", in.Not)
		return
	}
	fmt.Fprintf(w, "%s:\n", inbandAsked)
	if in.Restarted {
		fmt.Fprintf(w, "  %s\n", inbandRestarted)
	}
	for _, c := range in.Channels {
		fmt.Fprintf(w, "  %s: %s\n", c.Name, c.Said)
	}
}
