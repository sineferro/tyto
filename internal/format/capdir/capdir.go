// SPDX-License-Identifier: BSD-3-Clause

package capdir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/marker"
)

// Format is the version this package writes and the only one it reads.
const Format = 1

// Capture is capture.json: the run's metadata.
type Capture struct {
	Format     int       `json:"format"`
	Tool       string    `json:"tool"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	Target     string    `json:"target"`
	PlatformID string    `json:"platformId"`
	Role       string    `json:"role"`
	Note       string    `json:"note"`
	Auth       string    `json:"auth"`   // session or basic, as --auth gave it
	Family     string    `json:"family"` // the family the capture is read as: its run's --family, or a later tag's
	TLS        TLSFacts  `json:"tls"`
	HostState  HostState `json:"hostState"`
	Logout     string    `json:"logout"` // ok, failed, timeout, or none with Basic auth or no session made
	Sessions   Sessions  `json:"sessions"`
	Limits     Limits    `json:"limits"`
	Guards     Guards    `json:"guards"`
	Caps       []Cap     `json:"caps"` // per log entry collection reached, and other one whose members were cut, in reach order
	Stop       Stop      `json:"stop"`
	Exit       int       `json:"exit"`
	Probes     Probes    `json:"probes"`
	Pass2      string    `json:"pass2"` // default, all or none: what the second pass fetched again
	Skew       *Skew     `json:"skew,omitzero"`
	Runs       []Run     `json:"runs,omitzero"`   // every run, once the capture was resumed
	States     []string  `json:"states,omitzero"` // the named states the operator says the capture shows
	Unit       string    `json:"unit,omitempty"`  // the opaque label of the unit the capture is of
}

// Skew is the first parseable Date of the run less the local clock when its head was read, and the
// line of that answer.
type Skew struct {
	MS  int64 `json:"ms"`
	Seq int   `json:"seq"`
}

// Probes is the probe catalogue's version, and whether the run was let send it.
type Probes struct {
	Catalogue int  `json:"catalogue"`
	Enabled   bool `json:"enabled"`
}

// TLSFacts identify the unit by its certificate.
type TLSFacts struct {
	Version    string `json:"version"`
	Cipher     string `json:"cipher"`
	LeafSHA256 string `json:"leafSha256"`
	Subject    string `json:"subject"`
	Issuer     string `json:"issuer"`
}

// HostState maps each system to its PowerState, at the start and at the end; Changed is whether
// the two differ. A map not read, because the run stopped first, is nil, and Changed is given only
// with both.
type HostState struct {
	Start   map[string]string `json:"start,omitzero"`
	End     map[string]string `json:"end,omitzero"`
	Changed *bool             `json:"changed,omitzero"`
}

// Sessions snapshots the session collection at the start and at the end; a snapshot not read,
// because the run stopped first, is nil.
type Sessions struct {
	Start *SessionCount `json:"start,omitzero"`
	End   *SessionCount `json:"end,omitzero"`
}

// SessionCount is one snapshot: how many sessions were live, and whether ours was among them.
type SessionCount struct {
	Count int  `json:"count"`
	Own   bool `json:"own"`
}

// Limits are the load-contract settings the run used.
type Limits struct {
	IntervalMS      int   `json:"interval_ms"`
	TimeoutMS       int   `json:"timeout_ms"`
	BackoffBaseMS   int   `json:"backoffBase_ms"`
	BackoffCapMS    int   `json:"backoffCap_ms"`
	Retries         int   `json:"retries"`
	ErrorRun        int   `json:"errorRun"` // error answers in a row that set off a back-off wait and a health check
	MaxRequests     int   `json:"maxRequests"`
	MaxRuntimeMS    int   `json:"maxRuntime_ms"`
	ReloginWindowMS int   `json:"reloginWindow_ms"`
	MaxBody         int64 `json:"maxBody"`
	LogPages        int   `json:"logPages"`             // pages fetched after the first, per log entry collection
	LogEntries      int   `json:"logEntries"`           // entry resources fetched per log entry collection
	MaxMembers      *int  `json:"maxMembers,omitempty"` // members followed per other collection; none before the cap was
	MaxLinks        int   `json:"maxLinks"`             // links the crawl holds
	MaxLinkBytes    int64 `json:"maxLinkBytes"`         // bytes of their pointers, raw forms and keys
	LatencyFactor   int   `json:"latencyFactor"`        // times the previous request's time that paces the next send
	Pass2DelayMS    int   `json:"pass2Delay_ms"`        // the wait before the second pass
	Pass2Changes    int   `json:"pass2Changes"`         // changes kept per resource in volatile.json
	HealthFails     int   `json:"healthFails"`          // failed health checks in a row that stop the run
	MaxUnhealthyMS  int   `json:"maxUnhealthy_ms"`      // cumulative unhealthy time that stops the run
	ProbeTimeoutMS  int   `json:"probeTimeout_ms"`      // time allowed to each probe
}

// Cap is what the crawl fetched of one collection, named by its first page's key: of a log entry collection,
// the pages, the first included, and the entry resources; of another, no pages and the members sent. Count is
// the first page's Members@odata.count, when it had one.
type Cap struct {
	Collection string `json:"collection"`
	Pages      int    `json:"pages"`
	Entries    int    `json:"entries"`
	Count      *int   `json:"count,omitempty"`
}

// Guards counts the back-off waits taken, the error runs that fired, and the sends latency pacing held
// back longer than the interval and any back-off would have.
type Guards struct {
	Backoff int `json:"backoff"`
	Errors  int `json:"errors"`
	Latency int `json:"latency"`
}

// Request is one line of requests.jsonl. Headers are [name, value] pairs in wire order.
type Request struct {
	Seq         int         `json:"seq"`
	Phase       Phase       `json:"phase"`
	Method      string      `json:"method"`
	URL         string      `json:"url"`
	From        string      `json:"from"`
	ReqHeaders  [][2]string `json:"reqHeaders"`
	Status      int         `json:"status"`
	Reason      string      `json:"reason"`
	RawReason   bool        `json:"rawReason,omitzero"`
	RespHeaders [][2]string `json:"respHeaders"`
	// RawHeaders indexes the RespHeaders values that were not valid UTF-8, written with each invalid
	// byte as \xNN and a backslash as \\; RawReason says the same of Reason.
	RawHeaders []int  `json:"rawHeaders,omitempty"`
	Body       *Body  `json:"body,omitempty"`
	Timing     Timing `json:"timing_ms"`
	Reused     bool   `json:"reused"`
	// Resent marks the second send of a request whose reused connection failed before any byte of an
	// answer; it went on a new connection, so is never Reused.
	Resent bool   `json:"resent,omitzero"`
	Error  string `json:"error,omitempty"` // a transport error, when there was no response
}

// Body names a response body's file under the directory, with its length and SHA-256.
type Body struct {
	File   string `json:"file"`
	Len    int    `json:"len"`
	SHA256 string `json:"sha256"`
	// Coding is the content coding the body came in, gzip or deflate, which it was decoded from before it was
	// written; the line's headers name none.
	Coding string `json:"coding,omitempty"`
}

// Timing is in milliseconds.
type Timing struct {
	DNS     int `json:"dns"`
	Connect int `json:"connect"`
	TLS     int `json:"tls"`
	TTFB    int `json:"ttfb"`
	Total   int `json:"total"`
}

// Link is one line of links.jsonl.
type Link struct {
	From    string `json:"from"`
	Pointer string `json:"pointer"`
	Raw     string `json:"raw"`
	Key     string `json:"key"`
	Action  Action `json:"action"`
	Rule    Rule   `json:"rule,omitempty"` // why a skipped link was skipped
}

// Probe is one line of probes.jsonl: a catalogue entry, the path it was aimed at, and its outcome;
// Seq, only and always with sent, is its line in requests.jsonl.
type Probe struct {
	ID      ProbeID `json:"id"`
	Target  string  `json:"target"`
	Outcome Outcome `json:"outcome"`
	Seq     *int    `json:"seq,omitempty"`
}

// Volatile is volatile.json: what the second pass found, per resource it sent again, in pass order.
type Volatile struct {
	Complete  bool      `json:"complete"`
	Resources []Refetch `json:"resources"`
}

// Refetch is one resource the second pass sent again: its lines in both passes, and either the
// changes found, with whether they were capped and whether ETag and Content-Length changed, or the
// reason it was not compared.
type Refetch struct {
	URL           string   `json:"url"`
	First         int      `json:"first"`
	Second        int      `json:"second"`
	Compared      bool     `json:"compared"`
	Status        int      `json:"status"`
	Reason        string   `json:"reason,omitempty"`
	Changes       []Change `json:"changes,omitzero"`
	Capped        *bool    `json:"capped,omitzero"`
	ETagChanged   *bool    `json:"etagChanged,omitzero"`
	LengthChanged *bool    `json:"lengthChanged,omitzero"`
}

// Change is one difference between the passes: a JSON pointer and its kind.
type Change struct {
	Pointer string `json:"pointer"`
	Kind    string `json:"kind"`
}

// noneRefetched is volatile.json until the second pass is under way.
const noneRefetched = `{"complete":false,"resources":[]}` + "\n"

// Create writes the marker for tool as the first file of dir, which must exist and be empty, then
// capture.json. When it fails it leaves dir as it was given, empty.
func Create(dir string, tool marker.Tool, c Capture) (w *Writer, err error) {
	return begin(dir, c, func() error { return marker.Create(dir, tool, Format, c.Start) })
}

// CreateCarrying is Create with the marker line of another capture directory, as ReadMarker returned it,
// written as it was.
func CreateCarrying(dir string, line []byte, c Capture) (*Writer, error) {
	if err := checkMarker(line); err != nil {
		return nil, err
	}
	return begin(dir, c, func() error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		if len(entries) != 0 {
			return fmt.Errorf("capdir: %s is not empty", dir)
		}
		return atrest.WriteFile(filepath.Join(dir, marker.Name), line)
	})
}

// Dir is a capture directory read back. Close releases it.
type Dir struct {
	Capture  Capture
	Requests []Request
	Links    []Link
	Probes   []Probe
	Volatile Volatile

	root     *os.Root
	left     int64 // what the files and bodies still to be read may total
	bounds   Bounds
	linkSize int64 // the size of links.jsonl charged at the open, past which EachLink reads nothing
	borrowed bool  // OpenRoot: the root is the caller's to close

	charged map[int]bool // the lines whose bodies are charged, each once however often it is read
}

// Bounds bound what OpenRoot reads beyond Open's own limits. Bytes is the most every file and body read may total;
// a zero count is no bound. A line's request and response headers are each held to Headers, every header of either to
// Header, and both count toward AllHeaders.
type Bounds struct {
	Bytes      int64
	Lines      int // of requests.jsonl
	Headers    int // the request headers, or the response headers, of one line
	Header     int // the bytes of one header's name and value
	AllHeaders int // the request and response headers of every line together
	// ListHeaders bounds the request headers of every line together, and their response headers apart.
	ListHeaders int
	Volatile    int64 // the bytes of volatile.json; what its entries decode to is bounded apart
	// Held bounds what the lines of requests.jsonl hold once decoded: each its bytes, lineCost, and headerCost a
	// header.
	Held  int64
	Links int // the lines of links.jsonl EachLink reads
}

// A decoded line is a Request of about 250 bytes and each header a pair of strings of 32, held twice over while the
// slice of them grows.
const (
	lineCost   = 512
	headerCost = 64
)

// MaxLinkFile is the most bytes Open reads of links.jsonl or volatile.json: a run bounds both by its link
// limits, which have no ceiling of their own, so this is a ceiling no run near its defaults reaches.
const MaxLinkFile = 1 << 30

// MaxBody is the most bytes of one body Open's directory reads, the ceiling of a run's --max-body.
const MaxBody = 1 << 30

// Open reads the directory at path under DefaultTotal and no bound on counts, with links.jsonl read into Links. It is
// for a test that reads a directory of its own whole; a reader of one it did not make uses OpenCapture or OpenRoot.
func Open(path string) (*Dir, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	d, err := OpenRoot(root, Bounds{Bytes: DefaultTotal})
	if err == nil {
		d.borrowed = false
		err = d.EachLink(func(l Link) error { d.Links = append(d.Links, l); return nil })
	}
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	return d, nil
}

// OpenRoot reads the directory root is open on, through root alone and under b, so that what was checked of the
// directory and what is read of it are one, each file and body charged against b.Bytes. Close leaves root open.
func OpenRoot(root *os.Root, b Bounds) (*Dir, error) {
	d := &Dir{root: root, left: b.Bytes, bounds: b, borrowed: true}
	if err := d.read(); err != nil {
		return nil, err
	}
	return d, nil
}
