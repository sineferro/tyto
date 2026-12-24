// SPDX-License-Identifier: BSD-3-Clause

package roosttools

import (
	"context"
	"fmt"
	"strings"

	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/sanitize"
)

const recordSanitizeLong = `Make a recorded trace directory, an exporter /metrics file, or both, safe to share.

Each output is new, at --trace-out or --metrics-out, and is scanned where it is written. The report is written
beside the trace output, or beside the metrics output when there is no trace, unless --report names it. A trace
output keeps its marker and is stamped when the run finds nothing; {program} record verify then removes the marker. A
metrics output is one file, marked by the file beside it named for it with .UNSANITIZED added, which the run removes
only when it finds nothing: a run with findings leaves both. Inside a git work tree each output must be a path git
ignores, or the run is refused.

A flag can also be set under its name in the --config YAML file, and a flag beats the file; {env}KEY and {env}ROOST name
the key file and the roost as --key and --roost do. The roost is read for the rule files --rules names only. These
settings are keys of the file alone, with no flag: %s.`

const recordLong = `Record a Redfish client's traffic to a BMC, passed through unchanged.

Listens on loopback with a certificate made for the run, whose fingerprint is logged on standard error at
start, and relays to --upstream. SIGINT or SIGTERM stops accepting and gives what is in flight --drain to
finish; a second signal cuts it at once, and a third ends the run without waiting for the trace's writes.

A flag can also be set under its name in the --config YAML file, and a flag beats the file. These settings are keys of the
file alone, with no flag: %s. These limits are fixed and no setting: %s. --insecure-upstream is a flag alone. No
environment variable is read.

A {env} variable that no command of {program} reads is refused, naming it, so that a misspelt one is not dropped without a
word; those that begin {env}TEST_ belong to the tests and are not. {program} record ipmi refuses none: it passes the
environment to ipmitool.`

const recordVerifyLong = `Scan a trace and every sidecar with the sanitizer's residual scan.

Findings are listed on standard error by file and place, never by value, and so is each request other than a GET,
a HEAD, a session's create or its logout that was answered 2xx in a trace declared read-only. On the sanitizer's
stamped output of a trace, a clean scan removes the marker; the directory must hold only what the trace names, as
its stamp hashed it.`

const recordSummarizeLong = `Report what a trace shows of its client and its BMC, as JSON on standard output: per method and
path template the count, status counts and ttfb and duration percentiles; polling cadence; actions and the property
names of PATCHes; the flows around uploads and actions; concurrency and session use; protocol use; error answers and
slow paths. The report holds templates, counts, timings and property names, never a value, and states whether its
input carries the marker and the sanitizer's stamp. A template keeps a path's segments as the trace holds them, so
the report of a raw trace, one still marked, is raw too: keep it with the trace until the trace is sanitized.`

const recordShimLong = `Log an ipmitool call, then run it.

Appends to --log one JSON line of the call's sub-command words and option names, never a value: a word is logged
only from ipmitool's own sub-command vocabulary, and the first other word ends what is logged. The log is created
0600 and must be a private regular file. ipmitool then runs with the arguments, environment and standard streams
unchanged, and its exit code is this command's.`

var (
	recordExits = []exit.Row{
		{Kind: exit.OK, Words: "stopped cleanly"},
		{Kind: exit.Usage, Words: "usage or configuration error; nothing sent"},
		{Kind: exit.Unreachable, Words: "the upstream was never reached"},
		{Kind: exit.Policy, Words: "a request was refused as a relay"},
		{Kind: exit.Internal, Words: "internal error"},
		{Kind: 10, Words: "a record was lost, or a connection past the cap was closed unread"},
		{Kind: 11, Words: "the auth-failure limit was reached"},
		{Kind: 12, Words: "the upstream's certificate changed mid-run"},
		{Kind: 13, Words: "the drain cut a request in flight"},
	}
	recordSanitizeExits = []exit.Row{
		{Kind: exit.OK, Words: "clean"},
		{Kind: exit.Findings, Words: "residual findings: see the report"},
		{Kind: exit.Usage, Words: "usage error: a bad flag, key, input or path, or a filesystem the operator must fix"},
		{Kind: exit.Internal, Words: "internal error"},
	}
	recordVerifyExits = []exit.Row{
		{Kind: exit.OK, Words: "clean"},
		{Kind: exit.Findings, Words: "a finding"},
		{Kind: exit.Usage, Words: "usage error, or an output that is not what the trace and its stamp say"},
		{Kind: exit.Internal, Words: "internal error"},
	}
	recordSummarizeExits = []exit.Row{
		{Kind: exit.OK, Words: "reported"},
		{Kind: exit.Usage,
			Words: "usage error, a trace that is not one the proxy writes, or one past 65536 endpoints or 1048576 connections"},
		{Kind: exit.Internal, Words: "internal error: standard output could not be written"},
	}
	recordShimExits = []exit.Row{
		{Kind: exit.Usage,
			Words: "usage error, an ipmitool that is not there, or a log that cannot be written; ipmitool is not run"},
		{Kind: -1, Words: "ipmitool's own, or 128 and the signal's number when a signal killed it"},
	}
)

func recordTool() cli.Tool {
	return cli.Tool{
		Use: "record", Short: "Record a Redfish client's traffic to a BMC",
		Long: fmt.Sprintf(recordLong, strings.Join(config.Names(record.Flags, config.Config), ", "),
			strings.Join(config.Names(record.Flags, config.Default), ", ")),
		Exits: recordExits,
		Flags: record.Flags,
		Run: func(ctx context.Context, env config.Env, set map[string]string, _ []string) error {
			return record.Main(ctx, env, set)
		},
		Sub: []cli.Tool{
			{Use: "verify [--denylist file] [--waivers file] <trace directory>",
				Short: "Scan a trace for what it must not hold", Long: recordVerifyLong, Exits: recordVerifyExits,
				Flags: record.VerifyFlags, Args: cli.AnyArgs,
				Run: func(_ context.Context, env config.Env, set map[string]string, args []string) error {
					return record.Verify(env, set, args)
				}},
			{Use: "sanitize", Short: "Make a trace or metrics file safe to share",
				Long:  fmt.Sprintf(recordSanitizeLong, strings.Join(config.Names(sanitize.PairedFlags, config.Config), ", ")),
				Exits: recordSanitizeExits, Flags: sanitize.PairedFlags,
				Run: func(_ context.Context, env config.Env, set map[string]string, _ []string) error {
					return sanitize.Paired(env, set)
				}},
			{Use: "summarize <trace directory>", Short: "Report what a trace shows", Long: recordSummarizeLong,
				Exits: recordSummarizeExits, Args: cli.AnyArgs,
				Run: func(_ context.Context, env config.Env, _ map[string]string, args []string) error {
					return record.Summarize(env, args)
				}},
			{Use: "ipmi --log file [--ipmitool path] [--] <ipmitool arguments>",
				Short: "Log an ipmitool call's sub-command and option names, then run it", Long: recordShimLong,
				Exits: recordShimExits, Flags: record.ShimFlags, Passes: true, Args: cli.AnyArgs,
				Run: func(_ context.Context, env config.Env, set map[string]string, args []string) error {
					return record.Shim(env, set, args)
				}},
		}}
}
