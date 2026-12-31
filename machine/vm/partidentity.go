// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"

	"github.com/sineferro/libhootl/clock"
)

// PartIdentity is what a part of the machine is known by, as the program that serves the device of its slot is told it. A member
// that is empty is not told. The MAC address and the GUID are those of the part's first port, and the node GUID is the part's
// own, all in lower case with colons.
type PartIdentity struct {
	Serial     string `json:"serialNumber,omitempty"`
	PartNumber string `json:"partNumber,omitempty"`
	MAC        string `json:"mac,omitempty"`
	GUID       string `json:"guid,omitempty"`
	NodeGUID   string `json:"nodeGuid,omitempty"`
}

// member is an identity of one member, and what the log calls that.
type member struct {
	name string
	PartIdentity
}

// members are those that id has, the serial number first.
func (id PartIdentity) members() []member {
	return slices.DeleteFunc([]member{{"serial number", PartIdentity{Serial: id.Serial}},
		{"part number", PartIdentity{PartNumber: id.PartNumber}}, {"MAC address", PartIdentity{MAC: id.MAC}},
		{"GUID", PartIdentity{GUID: id.GUID}}, {"node GUID", PartIdentity{NodeGUID: id.NodeGUID}},
	}, func(m member) bool { return m.PartIdentity == PartIdentity{} })
}

const (
	identityPath = "/v0/card/identity"
	maxSaid      = 1 << 10 // of an answer that the log has
	maxSaidHead  = 8 << 10
)

// answering is the time that the programs of slots have to take an identity, which also ends with under and with p, if any.
func (v *VM) answering(under context.Context, p *proc) (context.Context, func()) {
	ctx, cancel := clock.WithTimeout(under, v.cfg.Clock, v.lim.control)
	if p != nil {
		v.goroutine(func() {
			select {
			case <-p.client.Done():
				cancel()
			case <-ctx.Done():
			}
		})
	}
	return ctx, cancel
}

// introduceAll has the program of each slot of fits that has a control socket told which part its device is, before a process
// that connects to them starts. The slots of a part whose program does not take that, or of which one has none to connect to, are
// taken out of with and keep the word for it: the host starts without the devices, which come as those of a part that is back do.
func (v *VM) introduceAll(under context.Context, fits []*fitting, with Slots) {
	ctx, done := v.answering(under, nil)
	defer done()
	v.naming.Lock()
	defer v.naming.Unlock()
	var all sync.WaitGroup
	parts := byPart(fits)
	for _, of := range parts {
		if i := controlled(of); i >= 0 && of[i].there {
			all.Go(func() {
				if first, words := unserved(of); first != nil {
					for k, word := range words {
						k.word = word
					}
					return
				}
				v.introduceSoon(ctx, of[i])
			})
		}
	}
	all.Wait()
	for _, of := range parts {
		words := map[*fitting]string{}
		var first *fitting
		for _, k := range of {
			if k.word == "" {
				continue
			}
			if words[k] = k.word; virtual(of) {
				words[k] += ", until the host's next start"
			}
			first = cmp.Or(first, k)
		}
		if first == nil {
			continue
		}
		bereft(of, first, words)
		for _, k := range of {
			k.there, k.tried, k.next = false, false, v.cfg.Clock.Now().Add(v.lim.eject)
			delete(with, k.slot)
		}
	}
}

// introduceSoon is introduce until the program is not busy: a process that ended just now may be connected still, for it.
func (v *VM) introduceSoon(ctx context.Context, k *fitting) {
	for busy := true; busy; {
		var word string
		word, busy = v.introduce(ctx, k)
		if word == "" || k.word == "" || ctx.Err() == nil { // else the time was up in the middle of a call, which says nothing
			k.word = word
		}
		if !busy {
			return
		}
		t := v.cfg.Clock.NewTimer(v.lim.again)
		select {
		case <-t.C():
		case <-ctx.Done():
		}
		t.Stop()
	}
}

// introduceTo is introduce for a device that p is about to be given.
func (v *VM) introduceTo(p *proc, k *fitting) (word string, busy bool) {
	ctx, done := v.answering(v.base, p)
	defer done()
	v.naming.Lock()
	defer v.naming.Unlock()
	return v.introduce(ctx, k)
}

// introduce tells the program that serves the device of k which part it is, as the machine has that part now, and gives the word
// for the slot where the device is not that part after it. It is busy where the program has a machine still that knows the device
// as another. VM.naming is held, so that no identity that was read earlier is told later.
func (v *VM) introduce(ctx context.Context, k *fitting) (word string, busy bool) {
	id := v.cfg.PartIdentity(k.Part)
	status, said := tellIdentity(ctx, k.Control, id)
	if status == http.StatusUnprocessableEntity {
		// It has no place for some member and does not say which. One that has no place for a number shows none that is wrong,
		// but every device has a serial number.
		for _, m := range id.members() {
			status, said = tellIdentity(ctx, k.Control, m.PartIdentity)
			if status == http.StatusUnprocessableEntity && m.Serial == "" {
				v.logSlot(k, fmt.Sprintf("its device has no place for the %s of %s", m.name, k.Part))
				status = http.StatusNoContent
			}
			if status != http.StatusNoContent {
				break
			}
		}
	}
	switch status {
	case http.StatusNoContent:
		return "", false
	case 0:
		return fmt.Sprintf("slot %d without its device, as no program answers at its control socket", k.slot), false
	case http.StatusConflict:
		return fmt.Sprintf("slot %d without its device, as another connection has it still", k.slot), true
	}
	v.logSlot(k, fmt.Sprintf("the program at its control socket answered %d: %q", status, said))
	return fmt.Sprintf("slot %d without its device, as its program did not take the identity of the part", k.slot), false
}

// logSlot has the log say what of the slot of k, once in a run of the program.
func (v *VM) logSlot(k *fitting, what string) {
	if k.said[what] {
		return
	}
	if k.said == nil {
		k.said = map[string]bool{}
	}
	k.said[what] = true
	v.logMu.Lock()
	defer v.logMu.Unlock()
	fmt.Fprintf(v.cfg.Log, "slot %d: %s\n", k.slot, what)
}

// tellIdentity tells the program at the unix socket at path that its device is the part id, and answers as post does.
func tellIdentity(ctx context.Context, path string, id PartIdentity) (status int, said []byte) {
	body, _ := json.Marshal(id)
	return post(ctx, path, identityPath, body)
}

// post makes a call at the unix socket at path, and gives the status that it is answered with, 0 for no answer, and the start of
// what the answer says.
func post(ctx context.Context, path, call string, body []byte) (status int, said []byte) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://device"+call, bytes.NewReader(body))
	if err != nil {
		return 0, nil
	}
	r.Header.Set("Content-Type", "application/json")
	once := &http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: maxSaidHead,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", path)
		}}
	answer, err := once.RoundTrip(r)
	if err != nil {
		return 0, nil
	}
	defer answer.Body.Close()
	said, _ = io.ReadAll(io.LimitReader(answer.Body, maxSaid))
	return answer.StatusCode, said
}
