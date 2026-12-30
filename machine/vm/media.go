// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/sineferro/libhootl/qemu/qmp"
	"github.com/sineferro/tyto/internal/fetch"
	"github.com/sineferro/tyto/machine/backend"
)

// MaxMedia is the most images a VM holds at once, each in a USB device of its own at a port of the controller mediaUSB.
const MaxMedia = 4

// What an image that could not be given is said to be, once for each slot, as the slot's word: "virtual media" and the slot's
// name, a colon, and one of these. The address is never in it.
const (
	MediaScheme  = "an address that is neither http nor https"
	MediaRefused = "an address that refused, or did not answer"
	MediaAnswer  = "an answer that was no image"
	MediaStalled = "a transfer that stalled or took too long"
	MediaLarge   = "an image that was too large"
	MediaStore   = "an image that could not be stored or attached"
	MediaMany    = "more images than the VM holds"
)

func slotWord(slot, cause string) string { return "virtual media " + slot + ": " + cause }

// limits are the bounds of the images and of the waits for them, set from defaults at Open, which a test of the package changes.
type limits struct {
	max         int64         // an image
	idle, total time.Duration // of a fetch: with no byte, and altogether
	launch      time.Duration // that a launch waits for what its boot is asked to start from
	eject       time.Duration // that a device taken out is waited for
	run         time.Duration // that a guest has run before it is asked to let go of a device
	control     time.Duration // that the programs of slots have to take the identity of a part
	again       time.Duration // before a program that was busy is told it again

	kernel, initramfs int64         // the files of a boot that another program ordered
	ordersPause       time.Duration // between two questions for the last order
	ordersAnswer      time.Duration // that the program has to answer one, beside the time that it is asked to wait
}

var defaultLimits = limits{
	max:    16 << 30,
	idle:   30 * time.Second,
	total:  30 * time.Minute,
	launch: time.Minute,
	eject:  5 * time.Second,
	// QEMU notes when it asked the guest by the guest's clock, in milliseconds, and takes 0 for an asking that does not lapse:
	// asked in the first one, it refuses to ask again until a reset. A guest whose firmware runs yet has to be asked again.
	run: 100 * time.Millisecond,

	control: 5 * time.Second,
	again:   500 * time.Millisecond,

	kernel:       maxKernel,
	initramfs:    maxInitramfs,
	ordersPause:  time.Second,
	ordersAnswer: 10 * time.Second,
}

const (
	imageFile = "media%d.img"
	partFile  = "media%d.part"
	isoAt     = 32769 // where an ISO 9660 volume holds its signature
)

// leftover is the name of a file that a run left which ended before it could remove its images, or the files of a boot.
var leftover = regexp.MustCompile(`^(media[0-9]+\.(img|part)|` + kernelFile + "|" + initramfsFile + ")$")

// slot is a virtual media slot that holds an image. Its fields are the VM's lock's, but at, which the device lock holds too.
type slot struct {
	name, addr string
	port       int // its USB port, which it keeps while it holds an image; 0 where there was no room
	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{} // closed once its fetch has ended, well or not
	file       string        // the image, once fetched
	cd         bool          // it holds an ISO 9660 volume
	word       string        // what could not be given of it
	at         *proc         // the process it is plugged into
}

func (s *slot) image() string { return fmt.Sprintf(imageFile, s.port) }

// pending is a launch that waits for the images of its boot, and whether its guest is to be launched stopped.
type pending struct {
	stop    chan struct{}
	stopped bool
}

// attach has what is attached to the computer be what att says, all of it: a slot that holds another image than it did, or none,
// lets go of that, and one with a new image has it fetched on a goroutine of its own, which no order waits for. A cable that is
// out is pulled from its card, and one that is not is put back; the device of a slot that has a part goes and comes with that.
// It is for the goroutine of an order.
func (v *VM) attach(att backend.Attached) {
	var want map[string]string
	var out []string
	var parts map[string]uint64
	mediaOK := att.Media == "" || json.Unmarshal([]byte(att.Media), &want) == nil
	cablesOK := att.Cables == "" || json.Unmarshal([]byte(att.Cables), &out) == nil
	partsOK := att.Parts == "" || json.Unmarshal([]byte(att.Parts), &parts) == nil
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return
	}
	if partsOK {
		v.parts = parts
	}
	if cablesOK {
		v.cables = map[string]bool{}
		for _, id := range out {
			v.cables[id] = true
		}
	}
	var drops []*slot
	keep := map[string]int{}
	if mediaOK {
		for name, s := range v.slots {
			if addr, held := want[name]; !held || addr != s.addr {
				drops = append(drops, s)
				if held {
					keep[name] = s.port
				}
			}
		}
	}
	v.mu.Unlock()
	for _, s := range drops {
		v.drop(s)
	}
	if mediaOK {
		v.seat(want, keep)
	}
	v.relink()
}

// seat gives each image that no slot holds a slot, at the port it had where it is changed, else at the lowest that is free,
// and has it fetched. Slots that find no port are the VM's too many, in the order of their names, and take ports as they free.
func (v *VM) seat(want map[string]string, keep map[string]int) {
	var fetching []*slot
	v.mu.Lock()
	taken := map[int]bool{}
	for _, s := range v.slots {
		taken[s.port] = true
	}
	for _, port := range keep {
		taken[port] = true
	}
	var waiting, names []string
	for name := range want {
		switch s := v.slots[name]; {
		case s == nil:
			names = append(names, name)
		case s.port == 0:
			waiting = append(waiting, name)
		}
	}
	slices.Sort(waiting)
	slices.Sort(names)
	for _, name := range append(waiting, names...) {
		port := keep[name]
		for p := 1; p <= MaxMedia && port == 0; p++ {
			if !taken[p] {
				port = p
			}
		}
		if port == 0 && v.slots[name] != nil {
			continue
		}
		s := &slot{name: name, addr: want[name], port: port, done: make(chan struct{})}
		v.slots[name] = s
		if s.port == 0 {
			s.word = slotWord(name, MediaMany)
			close(s.done)
			continue
		}
		taken[s.port] = true
		s.ctx, s.cancel = context.WithCancel(v.base)
		fetching = append(fetching, s)
	}
	v.mu.Unlock()
	for _, s := range fetching {
		v.goroutine(func() { v.fetchTo(s) })
	}
}

// drop ends what the slot has: its fetch, which it waits for, its device, and its files.
func (v *VM) drop(s *slot) {
	if s.cancel != nil {
		s.cancel()
		<-s.done
	}
	v.dev.Lock()
	v.mu.Lock()
	p := s.at
	s.at = nil
	if v.slots[s.name] == s {
		delete(v.slots, s.name)
	}
	v.mu.Unlock()
	if p != nil {
		v.unplug(p, s)
	}
	v.dev.Unlock()
	if s.port > 0 {
		for _, f := range []string{imageFile, partFile} {
			_ = os.Remove(filepath.Join(v.cfg.Directory, fmt.Sprintf(f, s.port)))
		}
	}
	v.inventory()
}

// dropAll lets go of every slot, as the end of a start does.
func (v *VM) dropAll() {
	v.mu.Lock()
	all := slices.Collect(maps.Values(v.slots))
	v.mu.Unlock()
	for _, s := range all {
		v.drop(s)
	}
}

// fetchTo fetches the image of s to a file, and plugs it into the guest if one runs.
func (v *VM) fetchTo(s *slot) {
	defer close(s.done)
	part := filepath.Join(v.cfg.Directory, fmt.Sprintf(partFile, s.port))
	err := v.fetchInto(s, part)
	if err == nil {
		err = os.Rename(part, filepath.Join(v.cfg.Directory, s.image()))
		if err != nil {
			err = fetch.ErrWrite
		}
	}
	if err != nil {
		_ = os.Remove(part)
	}
	v.mu.Lock()
	switch {
	case err == nil:
		s.file = filepath.Join(v.cfg.Directory, s.image())
		s.cd = isISO(s.file)
	case s.ctx.Err() == nil:
		s.word = slotWord(s.name, causeOf(err))
	}
	v.mu.Unlock()
	if err == nil {
		v.inventory()
		v.plugReady(s)
	}
}

func (v *VM) fetchInto(s *slot, part string) error {
	u, err := url.Parse(s.addr)
	if err != nil {
		return fetch.ErrAddress
	}
	f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fetch.ErrWrite
	}
	_, err = (&fetch.Fetch{Schemes: []string{"http", "https"}, Max: v.lim.max, Total: v.lim.total, Idle: v.lim.idle,
		Clock: v.cfg.Clock}).Get(s.ctx, u, f)
	if cerr := f.Close(); err == nil && cerr != nil {
		err = fetch.ErrWrite
	}
	return err
}

// causeOf is the fixed words for a fetch's error.
func causeOf(err error) string {
	for _, c := range []struct {
		err   error
		cause string
	}{{fetch.ErrScheme, MediaScheme}, {fetch.ErrAddress, MediaRefused}, {fetch.ErrStalled, MediaStalled},
		{fetch.ErrTooLarge, MediaLarge}, {fetch.ErrWrite, MediaStore}} {
		if errors.Is(err, c.err) {
			return c.cause
		}
	}
	return MediaAnswer
}

// isISO says whether the file holds the signature of an ISO 9660 volume.
func isISO(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sig := make([]byte, 5)
	_, err = f.ReadAt(sig, isoAt)
	return err == nil && string(sig) == "CD001"
}

// awaited is the signal that a fetch is still on its way, which the boot b may be asked to start from, nil where none is or the
// device that b asks for is there.
func (v *VM) awaited(b backend.Boot) <-chan struct{} {
	v.st.mu.Lock()
	_, there := v.st.target(nil, b.Target, b.Next)
	v.st.mu.Unlock()
	if there {
		return nil
	}
	return v.fetching()
}

// fetching is the signal that a fetch is still on its way, nil where none is.
func (v *VM) fetching() <-chan struct{} {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, s := range v.slots {
		select {
		case <-s.done:
		default:
			return s.done
		}
	}
	return nil
}

// inventory tells the store which images the guest will have, and where, as the slots are when it holds the store, so that
// two that end together never leave the older list.
func (v *VM) inventory() {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	v.mu.Lock()
	var inv []mediaDev
	for _, s := range v.slots {
		if s.file != "" {
			inv = append(inv, mediaDev{s.port, s.cd})
		}
	}
	v.mu.Unlock()
	slices.SortFunc(inv, func(a, b mediaDev) int { return a.port - b.port })
	v.st.media = inv
}

// boot launches the process of start, or, where its boot asks for what a fetch has still to bring, has a goroutine of its own
// wait for that and then launch, and returns at once. A kill, a newer start, a reset and Close end the wait: they take the
// pending launch out of the VM, as they take its process. One from d asks for nothing that a fetch brings.
func (v *VM) boot(start, resets uint64, b backend.Boot, d *directBoot) {
	if d != nil || !v.st.mediaBoot(b) || v.awaited(b) == nil {
		v.launch(start, resets, b, d, false)
		return
	}
	me := &pending{stop: make(chan struct{})}
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return
	}
	v.pend = me
	v.mu.Unlock()
	v.goroutine(func() { v.await(me, start, resets, b) })
}

// await waits for the fetches to end, as long as the launch wait, and launches as an order would. It looks again once it holds
// the orders, for an order that changed the media may have begun a fetch that the boot asks for.
func (v *VM) await(me *pending, start, resets uint64, b backend.Boot) {
	t := v.cfg.Clock.NewTimer(v.lim.launch)
	defer t.Stop()
	over := false
	for {
		for done := v.awaited(b); done != nil && !over; done = v.awaited(b) {
			select {
			case <-done:
			case <-t.C():
				over = true
			case <-me.stop:
				return
			}
		}
		select {
		case v.ord <- struct{}{}:
		case <-me.stop:
			return
		}
		if over || v.awaited(b) == nil {
			break
		}
		<-v.ord
	}
	defer func() { <-v.ord }()
	v.mu.Lock()
	ok, stopped := v.pend == me && !v.closed, me.stopped
	if ok {
		v.pend = nil
	}
	v.mu.Unlock()
	if ok {
		v.launch(start, resets, b, nil, stopped)
	}
}

// live is the process that runs, and its monitor, if devices may be given to it: it has greeted, and it has devices.
func (v *VM) live() (*proc, *qmp.Client) {
	v.mu.Lock()
	defer v.mu.Unlock()
	p := v.cur
	if p == nil || p.client == nil || p.nothing || p.ours {
		return nil, nil
	}
	return p, p.client
}

// plugReady gives the guest the image that s has fetched, if a process runs that has not got it.
func (v *VM) plugReady(s *slot) {
	v.dev.Lock()
	defer v.dev.Unlock()
	if p, c := v.live(); p != nil {
		v.plugOne(p, c, s)
	}
}

// give is what a process that has greeted is given before its guest is let go: the cables as they are, and every image there.
func (v *VM) give(p *proc) {
	v.dev.Lock()
	defer v.dev.Unlock()
	cur, c := v.live()
	if cur != p {
		return
	}
	v.links(p, c)
	v.mu.Lock()
	all := slices.Collect(maps.Values(v.slots))
	v.mu.Unlock()
	slices.SortFunc(all, func(a, b *slot) int { return a.port - b.port })
	for _, s := range all {
		v.plugOne(p, c, s)
	}
}

// plugOne plugs s into p if it is fetched and is not plugged into it, the device lock held. A slot that cannot be given says so.
func (v *VM) plugOne(p *proc, c *qmp.Client, s *slot) {
	v.mu.Lock()
	ok := s.file != "" && s.at == nil && s.ctx.Err() == nil
	v.mu.Unlock()
	if !ok {
		return
	}
	if v.plug(c, s) {
		v.mu.Lock()
		// A process that an order ended meanwhile does not hold the image, which its successor is given.
		if v.cur == p {
			s.at, s.word = p, ""
		}
		v.mu.Unlock()
		return
	}
	v.mu.Lock()
	if !p.ours {
		s.word = slotWord(s.name, MediaStore)
	}
	v.mu.Unlock()
}

// step is a command of the program with its arguments.
type step struct {
	cmd  string
	args map[string]any
}

// plug gives the guest s as a read-only USB device, a CD where the image is an ISO 9660 volume, and a disk else.
func (v *VM) plug(c *qmp.Client, s *slot) bool {
	node, usb, port := fmt.Sprintf("media%d", s.port), fmt.Sprintf("usb%d", s.port), fmt.Sprint(s.port)
	steps := []step{{"blockdev-add", map[string]any{"driver": "raw", "node-name": node, "read-only": true,
		"file": map[string]any{"driver": "file", "filename": s.file, "read-only": true}}}}
	if s.cd {
		steps = append(steps, step{"device_add", map[string]any{"driver": "usb-bot", "id": usb, "bus": "usb.0", "port": port}},
			step{"device_add", map[string]any{"driver": "scsi-cd", "id": fmt.Sprintf("cd%d", s.port), "bus": usb + ".0",
				"drive": node}},
			// The bot is not attached to the controller until it has a unit to answer for.
			step{"qom-set", map[string]any{"path": "/machine/peripheral/" + usb, "property": "attached", "value": true}})
	} else {
		steps = append(steps, step{"device_add", map[string]any{"driver": "usb-storage", "id": usb, "bus": "usb.0", "port": port,
			"drive": node}})
	}
	for _, st := range steps {
		if err := c.Run(v.base, st.cmd, st.args); err != nil {
			if !errors.Is(err, qmp.ErrBroken) {
				v.takeOut(c, s)
			}
			return false
		}
	}
	return true
}

// unplug takes s out of the guest p, the device lock held.
func (v *VM) unplug(p *proc, s *slot) {
	v.mu.Lock()
	c, ours := p.client, p.ours
	v.mu.Unlock()
	if c != nil && !ours {
		v.takeOut(c, s)
	}
}

// takeOut takes the device and then the image out of the program: the device first, and the image once the program says that the
// device is gone, or once that has taken too long.
func (v *VM) takeOut(c *qmp.Client, s *slot) {
	usb := fmt.Sprintf("usb%d", s.port)
	gone := v.expect(usb)
	defer v.unexpect(usb)
	t := v.cfg.Clock.NewTimer(v.lim.eject)
	defer t.Stop()
	if err := c.Run(v.base, "device_del", map[string]any{"id": usb}); err == nil {
		select {
		case <-gone:
		case <-c.Done():
		case <-t.C():
		}
	}
	_ = c.Run(v.base, "blockdev-del", map[string]any{"node-name": fmt.Sprintf("media%d", s.port)})
}

// expect is the signal that the program tells the device id was deleted.
func (v *VM) expect(id string) chan struct{} {
	v.mu.Lock()
	defer v.mu.Unlock()
	ch := make(chan struct{})
	v.deleted[id] = ch
	return ch
}

func (v *VM) unexpect(id string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.deleted, id)
}

// deletedEvent takes the program's word that a device is gone.
func (v *VM) deletedEvent(p *proc, data json.RawMessage) {
	var d struct{ Device string }
	if json.Unmarshal(data, &d) != nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if ch, ok := v.deleted[d.Device]; ok {
		close(ch)
		delete(v.deleted, d.Device)
	}
	p.letGo(d.Device)
}

// relink puts the cables of the process that runs as they are, and has its slots looked at.
func (v *VM) relink() {
	v.dev.Lock()
	defer v.dev.Unlock()
	if p, c := v.live(); p != nil {
		v.links(p, c)
		p.wake()
	}
}

// links has each card of p link up or down as its cable says, the device lock held. A cable that no card has is no change.
func (v *VM) links(p *proc, c *qmp.Client) {
	v.mu.Lock()
	out := make([]bool, len(v.cards))
	for k, card := range v.cards {
		out[k] = card.ID != "" && v.cables[card.ID]
	}
	v.mu.Unlock()
	for k, down := range out {
		if down == p.down[k] {
			continue
		}
		if c.Run(v.base, "set_link", map[string]any{"name": fmt.Sprintf("nic%d", k), "up": !down}) == nil {
			if p.down == nil {
				p.down = map[int]bool{}
			}
			p.down[k] = down
		}
	}
}

// words are what could not be given of the images, by the slots' names, and of the slots with a part, by their numbers.
func (v *VM) mediaWords() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	var words []string
	for _, s := range v.slots {
		if s.word != "" {
			words = append(words, s.word)
		}
	}
	slices.Sort(words)
	if v.cur != nil {
		for _, k := range v.cur.fittings {
			if k.word != "" {
				words = append(words, k.word)
			}
		}
	}
	return words
}
