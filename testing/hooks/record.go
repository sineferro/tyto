// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package hooks

var (
	recordFlush       slot[func(seq int)]
	recordStamp       slot[func(seq int, stamp string)]
	recordAccept      slot[func() error]
	recordOverhead    slot[func(seq int)]
	recordWrite       slot[func(seq int)]
	recordListen      slot[func()]
	recordRead        slot[func()]
	recordTakeOn      slot[func()]
	recordRoleRequest slot[func(path string, poll func() (bool, <-chan struct{}))]
	recordRoleStart   slot[func()]
	traceWrite        slot[func(file string, n int) (int, error)]
)

// OnRecordFlush calls f each time record has written and flushed the line of request seq. nil undoes it.
func OnRecordFlush(f func(seq int)) { recordFlush.set(f) }

// RecordFlush is what record calls once a line is on disk.
func RecordFlush(seq int) {
	if f := recordFlush.get(); f != nil {
		f(seq)
	}
}

// OnRecordStamp calls f each time record reads the clock for request seq's timing: "sent" once the request is
// upstream whole, "first" once the first byte of its answer is in; and with "answer" as the answer's final head is
// about to reach the client. nil undoes it.
func OnRecordStamp(f func(seq int, stamp string)) { recordStamp.set(f) }

// RecordStamp is what record calls once it has read the clock for a stamp.
func RecordStamp(seq int, stamp string) {
	if f := recordStamp.get(); f != nil {
		f(seq, stamp)
	}
}

// OnRecordAccept has record take each error f returns as the failure of an accept, before it accepts. nil
// undoes it.
func OnRecordAccept(f func() error) { recordAccept.set(f) }

// RecordAccept is what record calls before each accept.
func RecordAccept() error {
	if f := recordAccept.get(); f != nil {
		return f()
	}
	return nil
}

// OnRecordOverhead calls f once request seq has arrived and before it goes upstream, so time the clock moves in
// f is the proxy's own. nil undoes it.
func OnRecordOverhead(f func(seq int)) { recordOverhead.set(f) }

// RecordOverhead is what record calls between a request's arrival and its going upstream.
func RecordOverhead(seq int) {
	if f := recordOverhead.get(); f != nil {
		f(seq)
	}
}

// OnRecordWrite calls f each time record's writer takes the line of request seq, before it writes it; f may
// block, as a slow disk does. nil undoes it.
func OnRecordWrite(f func(seq int)) { recordWrite.set(f) }

// RecordWrite is what record's writer calls before it writes a line.
func RecordWrite(seq int) {
	if f := recordWrite.get(); f != nil {
		f(seq)
	}
}

// OnRecordListen calls f each time a run is about to bind its listener. nil undoes it.
func OnRecordListen(f func()) { recordListen.set(f) }

// RecordListen is what record calls before it binds its listener.
func RecordListen() {
	if f := recordListen.get(); f != nil {
		f()
	}
}

// OnRecordRead calls f each time a connection has read a request from its client, before it takes the request
// on; f may block. nil undoes it.
func OnRecordRead(f func()) { recordRead.set(f) }

// RecordRead is what record calls once it has read a request.
func RecordRead() {
	if f := recordRead.get(); f != nil {
		f()
	}
}

// OnRecordTakeOn calls f in the goroutine that accepts a run's client connections each time it begins reading one;
// f may block. nil undoes it.
func OnRecordTakeOn(f func()) { recordTakeOn.set(f) }

// RecordTakeOn is what record calls as it begins reading a client connection.
func RecordTakeOn() {
	if f := recordTakeOn.get(); f != nil {
		f()
	}
}

// OnRecordRoleRequest calls f each time the role read is about to ask for path, before it looks at its
// connection, with poll, which says whether the connection kept has spoken or ended and gives a channel closed at
// its next change; poll is nil when no connection is kept. f may block. nil undoes it.
func OnRecordRoleRequest(f func(path string, poll func() (bool, <-chan struct{}))) {
	recordRoleRequest.set(f)
}

// RecordRoleRequest is what record calls before each request of the role read.
func RecordRoleRequest(path string, poll func() (bool, <-chan struct{})) {
	if f := recordRoleRequest.get(); f != nil {
		f(path, poll)
	}
}

// OnRecordRoleStart calls f in the goroutine of the request whose answer started the role read, once the read has
// started; f may block. nil undoes it.
func OnRecordRoleStart(f func()) { recordRoleStart.set(f) }

// RecordRoleStart is what record calls once an answer has started the role read.
func RecordRoleStart() {
	if f := recordRoleStart.get(); f != nil {
		f()
	}
}

// OnTraceWrite calls f before each write of n bytes to a trace's files, with the file's name in its directory
// (trace.jsonl, bodies/3.req). The disk takes as many of the bytes as f grants, from 0 to n, and fails the rest
// with the error f returns, as a filling disk would; f may block, as a slow disk does. nil undoes it.
func OnTraceWrite(f func(file string, n int) (int, error)) { traceWrite.set(f) }

// TraceWrite is what the trace writer calls before each write of n bytes: it says how many to write, and the
// error for the rest.
func TraceWrite(file string, n int) (int, error) {
	if f := traceWrite.get(); f != nil {
		return f(file, n)
	}
	return n, nil
}
