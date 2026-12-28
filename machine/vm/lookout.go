// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"bytes"
	"strings"
)

// finding is what the firmware's console text says of where its boot got.
type finding uint8

const (
	handover finding = iota + 1 // the firmware started something that is not its own: a disk, the network, media
	nothing                     // the firmware has nothing to boot: it found none, or started its shell
	utility                     // the firmware started a file of its own that is not its shell: its setup or a boot menu
	refusal                     // the firmware could not start the kernel that it was given
)

const (
	maxLine   = 2 << 10 // the longest line that is read; a longer one is dropped whole
	maxEscape = 64      // the most bytes of an escape sequence that are swallowed; a longer one ends where it is
	maxString = 256     // the same for a string that a sequence opens

	shellFile = "7C04A583-9E3E-4F1C-AD65-E05268D0B4D1" // the file of the firmware's shell in its volume
)

// lookout reads a guest's console, as bytes come in chunks of any size, for the lines in which the firmware says where its boot
// got. Where a path leads decides what a line means, never the name that goes with it:
//
//	starting an entry whose path is a firmware volume's file: the shell is nothing to boot, any other, a setup or boot menu,
//	  is neither, and the lookout goes on looking, but for noting that it was started
//	starting any other entry: a handover
//	"No bootable option or device was found": nothing to boot
//
// It looks from arm until the first handover, through nothing to boot, which it says once: a person may still pick an entry
// in the shell or a menu. An entry that then fails to start arms it again, for the one the firmware tries next. It holds no
// more than one line, and does what it does byte by byte, so that where a chunk ends changes nothing.
//
// The firmware of a guest that was given a kernel says nothing of it. It clears the screen, and then starts the kernel: a line
// that is not the firmware's is a handover. Or it goes on to its boot entries, or the kernel crashes at once, which is a word
// of the firmware's too: each is a refusal. The first line of either kind is all that such a boot has: a guest may well write
// a firmware's words later.
type lookout struct {
	armed bool
	mode  mode
	left  int    // the bytes the sequence in hand may still swallow
	line  []byte // the text of the line so far, without the escape sequences and control characters
	long  bool   // the line is too long, and what is left of it goes unread
	entry string // the entry that was handed over to
	none  bool   // nothing to boot was said
	setup bool   // the setup or a menu was started, and nobody has taken that yet
	began bool   // the firmware started an entry since arm

	kernel bool // the guest was given a kernel
	wiped  bool // the screen was cleared since arm
}

type mode uint8

const (
	text   mode = iota
	escape      // after ESC
	csi         // in a control sequence, after ESC [
	str         // in a string, after ESC ]: it ends at BEL or at ESC \
	strEsc      // after an ESC in a string
)

// arm has the lookout look for a boot from the beginning, forgetting any line it holds: text of before is no part of what comes.
func (l *lookout) arm() {
	*l = lookout{armed: true, line: l.line[:0], kernel: l.kernel}
}

// feed reads b and calls found for each finding in it, in order.
func (l *lookout) feed(b []byte, found func(finding)) {
	for _, c := range b {
		l.byte(c, found)
	}
}

func (l *lookout) byte(c byte, found func(finding)) {
	switch l.mode {
	case escape:
		switch {
		case c == '[':
			l.mode, l.left = csi, maxEscape
		case c == ']':
			l.mode, l.left = str, maxString
		case c >= 0x20 && c <= 0x2f: // an intermediate byte goes on
		case c >= 0x30 && c <= 0x7e:
			l.mode = text
		default:
			l.mode = text
			l.byte(c, found)
		}
		return
	case csi:
		l.left--
		switch {
		case c >= 0x40 && c <= 0x7e:
			l.mode = text
			l.wiped = l.wiped || c == 'J'
			return
		case c >= 0x20 && c <= 0x3f && l.left > 0:
			return
		}
		l.mode = text
	case str:
		l.left--
		switch {
		case c == 0x07:
			l.mode = text
			return
		case c == 0x1b:
			l.mode = strEsc
			return
		case l.left > 0:
			return
		}
		l.mode = text
	case strEsc:
		l.mode = text
		if c == '\\' {
			return
		}
	}
	switch {
	case c == 0x1b:
		l.mode = escape
	case c == '\n':
		if !l.long {
			l.read(found)
		}
		l.line, l.long = l.line[:0], false
	case c < 0x20 || c == 0x7f || l.long:
	case len(l.line) == maxLine:
		l.line, l.long = l.line[:0], true
	default:
		l.line = append(l.line, c)
	}
}

// read takes a whole line.
func (l *lookout) read(found func(finding)) {
	_, said, ok := bytes.Cut(l.line, []byte("BdsDxe: "))
	if l.kernel {
		if l.armed && l.wiped && len(bytes.TrimSpace(l.line)) != 0 {
			l.armed = false
			f := handover
			if ok || bytes.HasPrefix(l.line, []byte("!!!! X64 Exception")) ||
				bytes.HasPrefix(l.line, []byte("Synchronous Exception at ")) {
				f = refusal
			}
			found(f)
		}
		return
	}
	if !ok {
		return
	}
	switch s := string(said); {
	case strings.HasPrefix(s, "No bootable option or device was found"):
		l.finish("", nothing, found)
	case strings.HasPrefix(s, "starting Boot"):
		entry, rest := entryOf(strings.TrimPrefix(s, "starting Boot"))
		if i := strings.LastIndex(rest, " from "); entry != "" && i >= 0 {
			l.finish(entry, classify(rest[i+len(" from "):]), found)
		}
	case strings.HasPrefix(s, "failed to start Boot"):
		if entry, _ := entryOf(strings.TrimPrefix(s, "failed to start Boot")); !l.armed && entry == l.entry {
			l.armed = true
		}
	}
}

func (l *lookout) finish(entry string, f finding, found func(finding)) {
	if l.armed && entry != "" && f != 0 {
		l.began = true
	}
	switch {
	case f == utility:
		l.setup = l.setup || l.armed
		return
	case !l.armed || f == 0 || f == nothing && l.none:
		return
	case f == nothing:
		l.none = true
	default:
		l.armed, l.entry = false, entry
	}
	found(f)
}

// entryOf splits the four hex digits that number a boot entry from what follows them; none if the text starts with others.
func entryOf(s string) (entry, rest string) {
	if len(s) < 4 {
		return "", s
	}
	for _, c := range []byte(s[:4]) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return "", s
		}
	}
	return strings.ToLower(s[:4]), s[4:]
}

// classify says what starting an entry of the device path means, and 0 where it means nothing.
func classify(path string) finding {
	switch {
	case path == "":
		return 0
	case !strings.HasPrefix(path, "Fv("):
		return handover
	case strings.Contains(strings.ToUpper(path), "FVFILE("+shellFile+")"):
		return nothing
	}
	return utility
}
