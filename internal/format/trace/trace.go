// SPDX-License-Identifier: BSD-3-Clause

package trace

import (
	"errors"
	"time"
)

// Format is the trace format version this package writes and reads.
const Format = 1

// File is the trace's name in its output directory.
const File = "trace.jsonl"

// MaxLine is the most bytes one line may take, its newline included: every head of one exchange at wire's
// limit, interim ones and trailers included, each escaped.
const MaxLine = 32 << 20

// The most elements one line may hold of each kind.
const (
	MaxFields  = 512 // in one header list
	MaxParams  = 512
	MaxParts   = 64
	MaxInterim = 8
)

var (
	// ErrMalformed is what every refusal of a trace's bytes or of a line to write wraps. A refusal names
	// the line and the rule broken, never the bytes.
	ErrMalformed = errors.New("trace: malformed")
	// ErrOver is returned when a trace holds more lines or bytes than the reader's limits allow.
	ErrOver = errors.New("trace: over the limits")
	// ErrPartial is returned, with the lines before it, when the last line has no newline.
	ErrPartial = errors.New("trace: last line incomplete")
)

// Limits bound what a reader takes: lines after the header, bytes in all, and the cost of its lines decoded, about
// what a reader that holds every one of them holds.
type Limits struct {
	Lines int
	Bytes int64
	Cost  int64
}

// DefaultLimits are the limits a tool streaming a trace uses; their cost is past what any trace within their bytes
// decodes to.
var DefaultLimits = Limits{Lines: 10_000_000, Bytes: 16 << 30, Cost: 1 << 40}

// RunLimits are the most of a trace a recording run writes, which the tools that hold a trace whole all read.
var RunLimits = Limits{Lines: 1 << 20, Bytes: 4 << 30, Cost: 256 << 20}

// Text is bytes as they came off the wire. It is written as a JSON string when it is valid UTF-8, else as
// {"base64": "..."}, so no byte is lost to JSON.
type Text string

// Field is one header line, written as [name, value].
type Field struct{ Name, Value Text }

// Param is one query parameter, written as [name] when its value is not kept, else [name, value].
type Param struct {
	Name  Text
	Value *Text
}

// RedfishParam says whether name is a query parameter whose value a line records: one that shapes a request and
// names no unit.
func RedfishParam(name string) bool {
	switch name {
	case "$expand", "$select", "$top", "$skip", "only":
		return true
	}
	return false
}

// Failure kinds and local refusals a line's status can carry in place of a response status.
const (
	Refused          = "refused"
	Reset            = "reset"
	Timeout          = "timeout"
	TLS              = "tls"
	TLSPin           = "tls-pin"
	Malformed        = "malformed"
	RefusedPolicy    = "refused-policy"
	RefusedRelay     = "refused-relay"
	RefusedAuthLimit = "refused-auth-limit"
	// RefusedRequest is a request refused before it was forwarded: one whose framing or Host the proxy will
	// not pass on.
	RefusedRequest = "refused-request"
)

// Why a body, or a part, was not stored.
const (
	ReasonUpload = "upload" // sent to an upload target
	ReasonSize   = "size"   // over 1 MiB
	ReasonError  = "error"  // its sidecar could not be made
)

// Status is a response's status code, 100 to 999, written as a number, or a failure, written as a string;
// exactly one is set.
type Status struct {
	Code    int
	Failure string
}

// Header is the trace's first line.
type Header struct {
	Format           int       `json:"format"`
	Proxy            string    `json:"proxy"`
	Mode             string    `json:"mode"`
	Label            string    `json:"label"`
	Start            time.Time `json:"start"`
	DownstreamSHA256 string    `json:"downstreamSha256"`
	Upstream         string    `json:"upstream"`
	// Intent is what the operator declared: "read-only" or "write".
	Intent string `json:"intent,omitempty"`
	// Sanitized is the stamp the sanitizer writes on its output of a trace, last, when its run exits 0.
	Sanitized *Sanitized `json:"sanitized,omitempty"`
}

// MaxRuleFiles is the most rule files a stamp names.
const MaxRuleFiles = 64

// Sanitized is the sanitizer's stamp: its version, the rule files it ran, the hash of the output it wrote, as its
// report defines an output's hash with the stamp left out, and the sha256 of its report.
type Sanitized struct {
	Sanitizer string     `json:"sanitizer"`
	Rules     []RuleFile `json:"rules"`
	Output    string     `json:"output"`
	Report    string     `json:"report"`
}

// RuleFile is one rule file a stamp names.
type RuleFile struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	SHA256  string `json:"sha256"`
}

// Body is a body's payload as recorded, decoded from its framing. File names its sidecar when any of it is
// stored; Stored is how many of its Len bytes the sidecar holds, and Truncated says a cap cut it. Reason says
// why a body was not stored at all. SHA256 is of all Len bytes. A request body cut short in transit has the
// Len it declared, and the hash of what came of it. An answer that has no body, by its status or its
// request's method, has Len 0 and no sidecar.
type Body struct {
	File      string `json:"file,omitempty"`
	Len       int64  `json:"len"`
	SHA256    string `json:"sha256"`
	Type      Text   `json:"type"`
	Stored    int64  `json:"stored"`
	Truncated bool   `json:"truncated,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Parts     []Part `json:"parts,omitempty"`
}

// Part is one part of a multipart body that is not stored whole: its headers, length and hash, and the
// sidecar of a part that is not a file.
type Part struct {
	Headers []Field `json:"headers"`
	Len     int64   `json:"len"`
	SHA256  string  `json:"sha256"`
	File    string  `json:"file,omitempty"`
	Reason  string  `json:"reason,omitempty"`
}

// Interim is a 1xx answer that came before the final one.
type Interim struct {
	Status  int     `json:"status"`
	Headers []Field `json:"headers"`
}

// ReqFlags are the request headers a line flags.
type ReqFlags struct {
	IfMatch      bool `json:"ifMatch"`
	IfNoneMatch  bool `json:"ifNoneMatch"`
	ContentType  Text `json:"contentType,omitempty"`
	ODataVersion bool `json:"odataVersion"`
}

// RespFlags are the response headers a line flags: Location as a templated path.
type RespFlags struct {
	ETag       bool `json:"etag"`
	Location   Text `json:"location,omitempty"`
	RetryAfter Text `json:"retryAfter,omitempty"`
}

// Line is one request as recorded. Seq and T, seconds since the trace's start, are taken when the request
// arrives; the line is written when it completes, so lines need not be in seq order. RespBytes counts the
// response body's bytes on the wire, framing included.
type Line struct {
	Seq            int       `json:"seq"`
	T              float64   `json:"t"`
	Label          string    `json:"label"`
	Conn           int       `json:"conn"`
	Method         Text      `json:"method"`
	Path           Text      `json:"path"`
	RawPath        Text      `json:"rawPath"`
	RawQuery       Text      `json:"rawQuery"`
	Query          []Param   `json:"query"`
	Auth           string    `json:"auth"`
	ReqHeaders     ReqFlags  `json:"reqHeaders"`
	ReqHeaderList  []Field   `json:"reqHeaderList"`
	RespHeaderList []Field   `json:"respHeaderList"`
	Interim        []Interim `json:"interim,omitempty"`
	Trailers       []Field   `json:"trailers,omitempty"`
	ReqBody        *Body     `json:"reqBody,omitempty"`
	RespBody       *Body     `json:"respBody,omitempty"`
	ReqBytes       int64     `json:"reqBytes"`
	RespBytes      int64     `json:"respBytes"`
	Status         Status    `json:"status"`
	RespHeaders    RespFlags `json:"respHeaders"`
	TTFBMs         float64   `json:"ttfb_ms"`
	DurMs          float64   `json:"dur_ms"`
	ProxyMs        float64   `json:"proxy_ms"`
	AbsIDs         int       `json:"absIds"`
	Rewrites       int       `json:"rewrites"`
	TaskOf         int       `json:"taskOf,omitempty"`
	// Origin is "proxy" for a request the proxy sent itself, empty for the client's.
	Origin string `json:"origin,omitempty"`
}

// OriginProxy marks a line the proxy originated.
const OriginProxy = "proxy"

// RoleUnknown is the role of an account the run could not read.
const RoleUnknown = "unknown"

// MaxRole is the most bytes a role may take.
const MaxRole = 64

// MaxCut is the most seqs a stop line names; CutMore counts the cut requests past them.
const MaxCut = 512

// Stop is how a run stopped: when, in seconds since the trace's start, and the seqs of the requests in flight
// that the drain cut.
type Stop struct {
	T       float64 `json:"t"`
	Cut     []int   `json:"cut"`
	CutMore int     `json:"cutMore"`
}

// Gap is a run of lines the writer lost: how many, and the first and last of their times, in seconds since the
// trace's start.
type Gap struct {
	Lost int     `json:"lost"`
	From float64 `json:"from"`
	To   float64 `json:"to"`
}

// Record is one line after the header, as written: a request's line, the role, a gap or the stop. Exactly
// one of its fields is set.
type Record struct {
	Line *Line
	Role string
	Gap  *Gap
	Stop *Stop
}
