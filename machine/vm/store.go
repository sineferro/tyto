// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"

	"github.com/sineferro/libhootl/files/wholefile"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/vm/efivars"
)

// What a boot that is not given what it was asked for says of it, once for each.
const (
	NoTarget     = "a boot target with no device"
	NoOption     = "boot options with no device"
	NoStore      = "variables that could not be read or written"
	StorePending = "variables with a write of the firmware's pending"
	NoRoom       = "network cards with no room"
)

// ErrVariables is the refusal of a variable store, or a template for one, that cannot be read.
var ErrVariables = errors.New("vm: variables not readable")

const (
	noneFile = "vars-none.fd" // the variables of a boot that finds nothing, which is a copy of the store
	readCap  = 4<<20 + 1      // the most that is read of a store: one byte past what it may be
	markName = "TytoBoot"
	markHead = 3
)

// The namespace of the variable that marks what we put in a store, which an OS never sees.
var (
	markGUID = efivars.GUID{0x6a, 0x31, 0x5e, 0x9c, 0x2d, 0x44, 0x4b, 0x1f, 0x93, 0x70, 0x1c, 0x8e, 0x52, 0xa7, 0xd0, 0x3b}
	le       = binary.LittleEndian
)

// mark is what a launch leaves in the store for the next one, of another VM on the directory as well: what it asked of the boot,
// and the order that the store had.
type mark struct {
	put   byte   // of markNext and markSetup
	next  uint16 // the entry of the next boot
	order []uint16
}

const (
	markNext  = 1
	markSetup = 2
)

func readMark(st *efivars.Store) (m mark) {
	b, ok := st.Get(markGUID, markName)
	if !ok || len(b) < markHead {
		return m
	}
	m.put, m.next = b[0], le.Uint16(b[1:])
	for b = b[markHead:]; len(b) >= 2; b = b[2:] {
		m.order = append(m.order, le.Uint16(b))
	}
	return m
}

func (m mark) write(st *efivars.Store) {
	if m.put == 0 && len(m.order) == 0 {
		st.Delete(markGUID, markName)
		return
	}
	b := le.AppendUint16([]byte{m.put}, m.next)
	for _, n := range m.order {
		b = le.AppendUint16(b, n)
	}
	st.Set(markGUID, markName, varAttrs&^4, b)
}

const varAttrs uint32 = 7 // of the variables of the boot namespace: they persist, and the firmware and an OS see them

// store is the VM's variables and what both sides of it know. Its lock comes before the VM's and after a process's read of its
// console: nothing waits for the machine or takes the VM's lock around a file.
type store struct {
	mu        sync.Mutex
	path      string
	disks     int
	cards     []Card            // each at the address that it has now
	opened    []Card            // as the VM was opened with them
	http      string            // the address that an HTTP boot's entry holds of a card that says none, "" for none
	dev       map[string]device // of the options of the machine that have one
	shown     []string          // the order that the machine shows before one is known
	known     string            // the order of the options last told or given, a JSON list; "" before there is one
	written   uint64            // how many orders have been put in the store
	owed      bool              // the last of them names media whose image is not in, and is to be put in again once it is
	taken     bool              // the firmware was seen to take the request that the store was given last
	unmet     []string
	media     []mediaDev // the images that the guest has or will have, by port
	redirects int        // how many exported ports the guest joins
}

// mediaDev is an image of the guest: its port, and whether it is an optical disk.
type mediaDev struct {
	port int
	cd   bool
}

func newStore(path string, options []BootOption, order []string, disks int, cards []Card, http string, redirects int) *store {
	s := &store{path: path, disks: disks, cards: cards, opened: cards, http: http,
		dev: map[string]device{}, shown: order, redirects: redirects}
	room := map[Device]int{DeviceDisk: disks, DeviceNetwork: len(cards), DeviceHTTP: len(cards), DeviceCD: MaxMedia,
		DeviceUSB: MaxMedia}
	seen := map[string]bool{}
	count := map[Device]int{}
	for _, o := range options {
		if seen[o.Reference] {
			continue
		}
		seen[o.Reference] = true
		k := count[o.Device]
		count[o.Device]++
		if k < room[o.Device] {
			s.dev[o.Reference] = device{o.Device, k}
		}
	}
	return s
}

// load reads the store.
func load(path string) (*efivars.Store, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := io.ReadAll(io.LimitReader(f, readCap))
	if err != nil {
		return nil, err
	}
	return efivars.Open(img)
}

// save has the volume img replace the one that the store's file begins with, in a file written whole beside it.
func (s *store) save(img []byte) error { return s.with(img, s.path) }

// with writes the store's file to path with the volume img in the place of its own.
func (s *store) with(img []byte, path string) error {
	src, err := os.Open(s.path)
	if err != nil {
		return err
	}
	defer src.Close()
	size, err := src.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	rest := io.NewSectionReader(src, int64(len(img)), size-int64(len(img)))
	return wholefile.Replace(path, func(f *os.File) error { return copySparse(f, io.MultiReader(bytes.NewReader(img), rest)) })
}

// Unmet is what the last launch of the host could not give its boot, in fixed words: a target with no device, options with
// none, a store that was unusable, and each PCIe slot that had no program as the host was to start or as it was lost; for as
// long as the VM lives, network cards with no room, and the functions of the PCI layout that are left out, counted by reason,
// or shown as an empty port, and its root buses that are not at their own address; and an image that could not be given, for each
// media slot that holds one, until the slot changes, which each word names and which never quotes an address.
func (v *VM) Unmet() []string {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	words := slices.Clone(v.st.unmet)
	if v.short {
		words = append(words, NoRoom)
	}
	words = append(words, v.layout.words()...)
	return append(words, v.mediaWords()...)
}

// mediaPort is the port of the image that d stands for, the k-th of its kind by port.
func (s *store) mediaPort(d device) (int, bool) {
	for _, m := range s.media {
		if at, _ := s.mediaAt(m.port); at == d {
			return m.port, true
		}
	}
	return 0, false
}

// mediaAt is the device that the image at port is: the k-th of its kind by port.
func (s *store) mediaAt(port int) (device, bool) {
	before := map[Device]int{}
	for _, m := range s.media {
		kind := DeviceUSB
		if m.cd {
			kind = DeviceCD
		}
		if m.port == port {
			return device{kind, before[kind]}, true
		}
		before[kind]++
	}
	return device{}, false
}

// exists says whether the VM has d.
func (s *store) exists(d device) bool {
	switch d.kind {
	case DeviceDisk:
		return d.index < s.disks
	case DeviceCD, DeviceUSB:
		_, ok := s.mediaPort(d)
		return ok
	}
	return d.index < len(s.cards)
}

// given is what a launch did of the boot's request, for its process to remember.
type given struct {
	asked   bool // the store asks something of the boot, until the firmware is seen to take it
	setup   bool // the firmware's setup was asked for
	ungiven bool // there is a device for the request, or it is for the setup, and the store could not take it
	noOrder bool // the store could not take an order that it has not got
}

// provision has the store and the cards ready for a process that will run on them as start: it tells the order that the guest
// left in the store, then puts in what the boot is given. A store that cannot be used is left as it is and said so.
func (v *VM) provision(start uint64, b backend.Boot) (g given) {
	s := v.st
	cards := v.addressed()
	v.mu.Lock()
	v.cards = cards
	v.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unmet = nil
	st, err := load(s.path)
	if err != nil {
		s.unmet = []string{storeWord(err)}
		return s.lacking(b)
	}
	was, _ := st.Bytes()
	s.readdress(st, cards)
	last := undo(st, s.taken)
	v.tellOrder(st, start)
	var noOption, owed bool
	known := s.known
	if b.Written != s.written || s.owed {
		noOption, owed, known = s.putOrder(st, b.Entries, known)
	}
	if b.Written == 0 {
		shellLast(st, last)
	}
	m := mark{order: st.Order()}
	g, noTarget := s.ask(st, b, &m)
	m.write(st)
	out, err := st.Bytes()
	if err == nil && !bytes.Equal(out, was) {
		err = s.save(out)
	}
	for _, w := range []struct {
		word string
		bad  bool
	}{{NoTarget, noTarget}, {NoOption, noOption}, {NoStore, err != nil}} {
		if w.bad {
			s.unmet = append(s.unmet, w.word)
		}
	}
	if err != nil {
		return s.lacking(b)
	}
	s.written, s.known, s.taken, s.owed = b.Written, known, false, owed
	return g
}

// copyTo writes the store to the file at path with nothing asked in it of a boot before. One that cannot be read is copied as it
// is.
func (s *store) copyTo(path string) error {
	if st, err := load(s.path); err == nil {
		undo(st, s.taken)
		if img, err := st.Bytes(); err == nil {
			return s.with(img, path)
		}
	}
	return copyNew(s.path, path)
}

// took notes, as a process that was asked something is over, whether its firmware took it.
func (s *store) took(taken bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.taken = taken
}

func storeWord(err error) string {
	if errors.Is(err, efivars.ErrPending) {
		return StorePending
	}
	return NoStore
}

// readBack tells the machine the order that the store has now, if it is not the one last told or given.
func (v *VM) readBack(start uint64) {
	s := v.st
	if len(s.dev) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A store that cannot be read, while a guest may be writing it, is no news.
	if st, err := load(s.path); err == nil {
		v.tellOrder(st, start)
	}
}

// tellOrder tells the machine the order of the options in st, the store lock held.
func (v *VM) tellOrder(st *efivars.Store, start uint64) {
	s := v.st
	text, ok := s.seen(st)
	if !ok || text == s.known {
		return
	}
	s.known = text
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.closed {
		v.push(told{act: machine.GuestOrder{Computer: v.cfg.Computer, Start: start, Written: s.written, Entries: text}})
	}
}

// given is how many orders have been put in the store, by which a reset tells whether its boot needs a new process.
func (s *store) given() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.written
}

// putOrder writes the order that the machine gave: the entries of the devices its options stand for, in its order, and every
// other entry after them as it was. An option with no device is left out and said, and where it is of media whose image may
// yet come in, the order is owed. It says too the order now known to both.
func (s *store) putOrder(st *efivars.Store, text, known string) (noOption, owed bool, now string) {
	refs, ok := refsOf(text)
	switch {
	case text == "":
		return false, false, ""
	case !ok:
		return false, false, known
	}
	var numbers []uint16
	for _, ref := range refs {
		d, has := s.dev[ref]
		if !has || !s.exists(d) {
			noOption = true
			owed = owed || has && (d.kind == DeviceCD || d.kind == DeviceUSB)
			continue
		}
		if n, ok := s.entry(st, d, true); ok && !slices.Contains(numbers, n) {
			numbers = append(numbers, n)
		}
	}
	if len(numbers) > 0 {
		rest := slices.DeleteFunc(st.Order(), func(n uint16) bool { return slices.Contains(numbers, n) })
		st.SetOrder(append(numbers, rest...))
	}
	return noOption, owed, refsText(refs)
}

// entry is the number of the boot entry for a device: the first of its entries in the boot order that the firmware takes, else
// any that it would, else with idle one that is not active, else one that is made. An image that the VM does not have has none.
func (s *store) entry(st *efivars.Store, d device, idle bool) (uint16, bool) {
	order, best := st.Order(), []efivars.Option{}
	for _, o := range st.Options() {
		if got, ok := s.deviceOf(o.Path); ok && got == d && (idle || active(o)) && s.stated(o.Path, d) {
			best = append(best, o)
		}
	}
	slices.SortStableFunc(best, func(a, b efivars.Option) int {
		rank := func(o efivars.Option) int {
			r := slices.Index(order, o.Number)
			if r < 0 {
				r = len(order)
			}
			if !active(o) {
				r += len(order) + 1
			}
			return r
		}
		return rank(a) - rank(b)
	})
	if len(best) > 0 {
		return best[0].Number, true
	}
	path, ok := s.pathOf(d)
	if !ok {
		return 0, false
	}
	n := uint16(0)
	for ; n < 0xffff; n++ {
		if _, used := st.Get(efivars.Global, bootName(n)); !used {
			break
		}
	}
	title := fmt.Sprintf("tyto %s %d", d.kind, d.index+1)
	st.Set(efivars.Global, bootName(n), varAttrs, efivars.Option{Attributes: activeBit, Title: title, Path: path}.Bytes())
	return n, true
}

// address is what an HTTP boot's entry for the card of that index holds.
func (s *store) address(card int) string {
	if n := s.cards[card].Network; n != nil {
		return n.HTTP
	}
	return s.http
}

// stated says whether an entry for d holds the address that the network gives an HTTP boot, or none where it gives none: an
// entry made for another address goes there.
func (s *store) stated(p efivars.Path, d device) bool {
	if d.kind != DeviceHTTP {
		return true
	}
	nodes, err := p.Nodes()
	return err == nil && len(nodes) == 5 && string(nodes[4].Data) == s.address(d.index)
}

func bootName(n uint16) string { return fmt.Sprintf("Boot%04X", n) }

// activeBit is the attribute of an entry without which the firmware passes it over in the boot order.
const activeBit = 1

func active(o efivars.Option) bool { return o.Attributes&activeBit != 0 }

// kindOf says whether the entry numbered n is a file of the firmware's own, and whether it is the shell.
func kindOf(st *efivars.Store, n uint16) (own, shell bool) {
	options := st.Options()
	if i := slices.IndexFunc(options, func(o efivars.Option) bool { return o.Number == n }); i >= 0 {
		return firmwareFile(options[i].Path)
	}
	return false, false
}

// shellLast puts the entries that the firmware added behind the shell, and are no files of its own, ahead of it, as it adds the
// entries of devices that it had not seen before: the shell is the last of what can boot. One of the order that was known
// stands where the guest put it.
func shellLast(st *efivars.Store, known []uint16) {
	order := st.Order()
	at := slices.IndexFunc(order, func(n uint16) bool { _, shell := kindOf(st, n); return shell })
	if at < 0 {
		return
	}
	var added, left []uint16
	for _, n := range order[at+1:] {
		if own, _ := kindOf(st, n); own || slices.Contains(known, n) {
			left = append(left, n)
		} else {
			added = append(added, n)
		}
	}
	if len(added) > 0 {
		st.SetOrder(slices.Concat(order[:at], added, []uint16{order[at]}, left))
	}
}

// lacking is what a boot is given where the store cannot be used, of what one in order would have taken.
func (s *store) lacking(b backend.Boot) given {
	_, ok := s.target(nil, b.Target, b.Next)
	return given{ungiven: ok || b.Target == setupTarget, noOrder: b.Written != s.written}
}

// ask puts the request of the boot in st: the entry of the device it names, as the next boot, or the bit that asks for the
// setup, and notes in m what it put, so that the next launch can take it back. One that stands is asked at each launch, and the
// guest's order is left as it is. It says whether the request names no device.
func (s *store) ask(st *efivars.Store, b backend.Boot, m *mark) (g given, noTarget bool) {
	switch b.Target {
	case "", "None":
		return g, false
	case setupTarget:
		word, _ := st.Get(efivars.Global, "OsIndications")
		word = append(word, make([]byte, 8-min(len(word), 8))...)
		if word[0]&1 == 0 {
			word[0] |= 1
			st.Set(efivars.Global, "OsIndications", varAttrs, word)
			m.put |= markSetup
		}
		return given{asked: true, setup: true}, false
	}
	d, ok := s.target(st, b.Target, b.Next)
	var n uint16
	if ok {
		n, ok = s.entry(st, d, false)
	}
	if !ok {
		return g, true
	}
	m.put, m.next = markNext, n
	st.Set(efivars.Global, "BootNext", varAttrs, le.AppendUint16(nil, m.next))
	return given{asked: true}, false
}

// undo takes out of st what the mark says we put in, and is the order that the mark has: the entry if it is still the next boot,
// and the bit if it still asks for the setup. What was taken is gone, and what stands there is the guest's.
func undo(st *efivars.Store, taken bool) (known []uint16) {
	m := readMark(st)
	if next, _ := st.Get(efivars.Global, "BootNext"); !taken && m.put&markNext != 0 &&
		bytes.Equal(next, le.AppendUint16(nil, m.next)) {
		st.Delete(efivars.Global, "BootNext")
	}
	if word, _ := st.Get(efivars.Global, "OsIndications"); !taken && m.put&markSetup != 0 && len(word) > 0 {
		word[0] &^= 1
		st.Set(efivars.Global, "OsIndications", varAttrs, word)
	}
	return m.order
}
