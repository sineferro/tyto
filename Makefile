# Local targets that mirror CI (.github/workflows/unit.yml). Plain `make` only builds, as CodeQL's
# autobuild runs it; `make check` runs the full check.

SHELL       := bash
GO          ?= go
GOLANGCI    ?= github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
GATES       ?= testing/gates/tools.txt
# The gates files CI judges, which make gate-ci runs.
CIGATES     := $(addprefix testing/gates/,tools.txt replay.txt model.txt telemetry.txt proxy.txt ipmi.txt host.txt emulated.txt)
FUZZTIME    ?= 30s
SHA256SUM   ?= sha256sum
PUBDOCS     := internal/rules/files/public-documents.txt
# The packages whose tests run in several processes at once, each as -shard PACKAGE=COUNT, and the recorded times the split
# is balanced by (make times rewrites them). The rest run in one process. A package runs in no more processes at once
# than the machine has CPUs. testing/clients runs as a process of its own, so that its long build of a pinned client
# starts first, by its recorded time, rather than at the alphabetical tail of the rest.
SHARDED     := ./capture/e2e=2 ./author/e2e=2 ./sanitize/e2e=5 ./node=2 ./node/e2e=3 ./testing/fixtures=2 ./testing/clients=1
SHARDS      := $(addprefix -shard ,$(SHARDED))
TIMES       := internal/dev/shard/times.txt
SHARD        = $(GO) run ./internal/dev/shard -go '$(GO)' $(SHARDS) -times $(TIMES)
# The packages race leaves out though their test binaries start goroutines, because the concurrency they exercise does not
# matter. Packages whose test binaries start none are left out unlisted, but every e2e package is listed here or in
# RACEALSO, or race does not start. testing/fixtures: its goroutines are the stub BMC's, which testing/stubbmc keeps under
# the detector. ingest/importer, ingest/recorded, ingest/generate and platform/profile start none of their own, and their
# tests run one at a time (generate's one goroutine only stands in for a failing test); the memo profile shares is
# internal/clone's, which runs under the detector. author starts none and shares nothing; internal/cli/command races the
# interrupt that ends a scaffold. platform and scenario start none either, and the only goroutine their binaries hold is
# internal/atrest's wait for a lock, which runs under the detector; testing/roostrun races whole scenarios run at once.
# author/e2e: its nodes only answer a test beside them, and node, node/e2e, serve and compare race them. capture/e2e: the
# capture's goroutines (the abandon watcher, the signal handler, the prompt reader) only hand off by channel or cancel,
# and capture's own tests abandon a run in flight under the detector. sanitize/e2e: the sanitizer is single-threaded but
# for the trace writer, which internal/format/trace keeps under it.
RACESKIP     = ./testing/fixtures ./ingest/importer ./ingest/recorded ./ingest/generate ./platform/profile ./author \
	./platform ./scenario ./author/e2e ./capture/e2e ./sanitize/e2e
# The packages race runs though it would not choose them. First those whose test binaries hold no go statement of the
# module's: their tests exist for the detector, and start goroutines themselves or through AfterFunc. clock: its clocks
# are safe to read while driven. view/life: every method of a surface is safe from any goroutine. view/ipmi: sessions
# ended and counted while datagrams come. internal/atrest: parallel opens of one directory. internal/wire,
# internal/transport: clients against servers on goroutines of the tests. Then the e2e packages whose tests exercise
# concurrency themselves. node/e2e: clients and operators at once on a node whose machine moves, resets and changes level
# under them. controller/e2e: many clients beside log reads and clock steps, and writes queued behind one held.
# record/e2e: requests in flight through the proxy as it cuts, drains and stops, which no test of record's own starts
# whole.
RACEALSO     = ./clock ./view/life ./view/ipmi ./internal/atrest ./internal/wire ./internal/transport ./node/e2e \
	./controller/e2e ./record/e2e
# The untagged pass runs the tests the tag leaves out of the build, which -untagged-only finds, and these besides: a
# file only the release build compiles (built !testhooks) is exercised by no tagged test, and with the release-only
# tests these are the fewest that fail when one of those files misbehaves, as scripts/release-mutants.sh proves.
# sanitize/e2e TestEphemeralKey builds its capture and trace through capture's and record's release hooks, and
# sanitizes them under sanitize's and the trace format's release bounds; TestTraceLogsDropped meets sanitize's release
# decode budget. internal/version TestVersion reads the version a release binary reports.
RELEASEALSO  = ./sanitize/e2e=TestEphemeralKey,TestTraceLogsDropped ./internal/version=TestVersion
# test's untagged pass.
RELEASEPASS  = $(SHARD) $(PARTARG) -untagged-only testhooks $(addprefix -also ,$(RELEASEALSO)) $(call JSONOUT,test-plain) \
	-- -timeout 20m $(TESTFLAGS)
# JSONDIR=<dir> also keeps each run's events as go test -json in that directory, for their times.
JSONOUT      = $(if $(JSONDIR),-json-out $(JSONDIR)/$(1).json)
# COUNT=1 runs every test again; without it a test whose package and inputs are unchanged keeps Go's cached result.
COUNT       ?=
# PART=k/N runs only part k of N balanced parts of test and race, so that N jobs together run everything once.
PART        ?=
PARTARG      = $(if $(PART),-part $(PART))
TESTFLAGS    = $(if $(COUNT),-count=$(COUNT))
# The revision label a run on a roost reports beside the roost's digest: what git says of the roost's work tree, read here
# since tyto runs no git; empty where the roost is not the top of a work tree of its own, whose revision would be that
# of a repository around it. ROOST_REVISION=<label> gives another.
ROOST_REVISION = $(shell top=$$(git -C '$(1)' rev-parse --show-toplevel 2>/dev/null) && \
	[ "$$top" = "$$(cd '$(1)' 2>/dev/null && pwd -P)" ] && git -C '$(1)' describe --always --dirty --abbrev=40 2>/dev/null)
# The version stamp, read from git when a target uses it; empty outside a work tree, which leaves the
# version to Go's build information.
VERSION      = $(shell scripts/version.sh 2>/dev/null)
LDFLAGS      = -X github.com/sineferro/tyto/internal/version.stamped=$(VERSION)
# The gate checker. A gates file names the packages its Go cases run in and the scenarios its case lines are carried by:
# gatecheck -names lists those scenarios, and it judges a run of the suites and a run of the scenarios.
GATECHECK    = $(GO) run -ldflags '$(LDFLAGS)' ./internal/dev/gatecheck
# The scenarios that run on a host's virtual machine, as well as on the simulated host.
JOURNEYS     = host-provision host-run
# Where the guest's kernel is kept, unpacked from the pinned packages, so that every run builds the same guest.
KERNELDIR   ?= $(or $(XDG_CACHE_HOME),$(HOME)/.cache)/tyto/guest-kernel
# A command's prefix that fetches the pinned kernel into KERNELDIR and runs the command with the guest build's inputs set.
GUESTKERNEL  = kernel=$$(scripts/guest-kernel.sh '$(KERNELDIR)') && \
	while IFS= read -r line; do export "$$line"; done <<< "$$kernel" &&
# How long the journey scenarios may take on a host's virtual machine, the guest's build with them.
VMTIMEOUT   ?= 20m
# The scenarios that run on a node whose BMC is the SDK image in an emulator, as well as on the simulated controller: those
# whose text states nothing that only the simulation does, which are power and resets through the service's own Redfish, power
# and boot flags over IPMI, and connection faults. Those of a machine share one boot, so each starts with the host brought to
# its captured power state, and the order they run in still matters for what the firmware holds besides. Those that require a
# host that is on run on host-on. Left off, each for its reason:
#   bios-enumerations: judges staged settings against the enumeration the capture holds
#   bios-settings: judges staged settings and post codes the simulated controller keeps
#   bios-unenumerated: judges the gap list the simulated controller keeps
#   bmclib-boot: not yet tried on a firmware
#   bmclib-media-protocol: needs virtual media, which the host platform does not offer
#   bmclib-media: needs virtual media, which the host platform does not offer
#   bmclib-power: not yet tried on a firmware
#   bmclib-relay: needs a relay
#   boot-override: compares the override with the capture's boot targets
#   boot-target-kept: judges where the simulated machine keeps a boot's target
#   checks-long: tries the runner's own checks, not the controller
#   checks-short: tries the runner's own checks, not the controller
#   client-ac-loss: advances the clock by minutes past an AC loss
#   client-ac-scheduled: advances the clock by minutes, and schedules
#   client-boot-held: compares the boot override with the capture's
#   client-boot: compares the boot override with the capture's
#   client-continuous: compares the boot override with the capture's
#   client-controller-reset: resets the controller through the simulated one's call
#   client-inventory-links: judges inventory links against the capture
#   client-inventory: writes firmware into the machine and reads the capture's inventory
#   client-nmi: advances the clock by minutes
#   client-odata: judges OData annotations against the capture
#   client-os: advances the clock by minutes over the host's OS
#   client-power: advances the clock by an hour
#   client-read: judges a body against the capture
#   client-reset-force-on: needs ForceOn, which the capture of the host does not allow
#   client-reset-force-restart-power: advances the clock by minutes
#   client-reset-force-restart: not yet tried on a firmware
#   client-reset-graceful-restart: not yet tried on a firmware
#   client-reset-graceful-shutdown: not yet tried on a firmware
#   client-reset-power-cycle: not yet tried on a firmware
#   client-service: judges the service root against the capture
#   client-telemetry: needs sensors and advances the clock
#   client: judges the service root against the capture
#   controller-calls: calls the simulated controller's factory default and lockdown
#   controller-unknown: calls the simulated controller's factory default and lockdown
#   desync-boot-order: arms a desync on the simulated controller
#   desync-power-on: arms a desync on the simulated controller
#   downgrade-blocked: needs firmware updates the simulated controller takes
#   event-absent: judges the simulated controller's event log
#   fault-absent: needs a riser, and advances the clock
#   fault-condition: needs a riser, and resets the simulated controller
#   fault-freeze: freezes a reading the simulated controller shows
#   fault-hold: holds a reading the simulated controller shows
#   fault-link: judges link widths the simulated controller shows
#   fault-misseat: needs a riser
#   fault-range: offsets a reading the simulated controller shows
#   gofish-boot: compares the boot override with the capture's
#   gofish-media: needs virtual media, which the host platform does not offer
#   gofish: judges bodies against the capture
#   host-provision: needs the host's virtual machine
#   host-run: needs the host's virtual machine and IPMI over LAN
#   ipmi-account: requires an accounts collection in the roost's data, and neither host's nor host-on's holds one
#   ipmi-event-log: needs the event log Events and the part card1 to remove, and the host platform has no event log or parts
#   ipmi-sensor: needs the sensor CardTemp in the roost's data and its signal card1.temp0, and the host platform has no sensors
#   level-act: levels the simulated controller
#   level-steps: levels the simulated controller
#   network-link: levels the simulated controller and advances the clock
#   operator-acts: scales the clock and pins the simulated controller's session timeout
#   own-account-deleted: judges account rules the family states, not the firmware's
#   pair-attribution: needs a pair of controllers
#   pair-dark-far: needs a pair of controllers
#   pair-dating: needs a pair of controllers
#   pair-far-answering: needs a pair of controllers
#   pair-operator: needs a pair of controllers
#   pair-readiness: needs a pair of controllers
#   pair-reset: needs a pair of controllers
#   pin-targets: pins values on the simulated controller
#   provision-accounts: judges accounts against the family's rules and advances the clock
#   query-head: judges a head against the capture
#   relay-acts: needs a relay
#   relay-controller-calls: needs a relay
#   relay-controller-reset: needs a relay
#   relay-held-pin: needs a relay
#   relay-not-ready: needs a relay
#   relay-pins: needs a relay
#   relay-pin-targets: needs a relay
#   relay-report-pins: needs a relay
#   relay-reset-type: needs a relay
#   relay-status-fault: needs a relay
#   relay-validity: needs a relay
#   relevel-fresh: levels the simulated controller
#   relevel: writes firmware the simulated controller levels to
#   self-level: writes firmware the simulated controller levels to
#   sessions-kept: resets the simulated controller and expects its sessions kept
#   standin-bios-registry: judges the stand-in settings registry of the simulated controller
#   standin-host-off: needs a pair of controllers
#   standin-report-phase: needs a metric report
#   standin-stored-settings: needs stored settings
#   status-fault: faults a status by method and path, which an emulated node refuses
#   stored-etag: needs stored settings
#   surface-crash: crashes the simulated controller's surface
#   surface-load: hangs the simulated controller's surface, and advances the clock
#   tool-golden: compares a golden of the capture
#   tool-json: tries the runner's own tools, not the controller
#   tool-text: tries the runner's own tools, not the controller
#   virtual-media: needs virtual media, which the host platform does not offer
EMULATED     = connection-faults gofish-power ipmi-power ipmi-boot
# How long those scenarios may take: a boot of up to 10m for each of host and host-on, then for each of the six runs on
# them up to 6m to bring the machine and the firmware to its start and 3m for its steps. A firmware lost between two fails
# the machine's others without waiting it out again.
EMUTIMEOUT  ?= 75m
# The gate cases that only the live tests of the emulated controller carry, and how long the tests of one package may take:
# the bound that catches a hung package, not the sum of its waits' own bounds. A whole journey took some 29m on the SDK
# image and 10m on the second board's on a loaded machine; each bound is well above that and below the job's own.
LIVEGATES    = testing/gates/emulated-live.txt
LIVETIMEOUT ?= $(if $(filter catalina,$(JOURNEY)),20m,$(if $(JOURNEY),40m,60m))
# The scenario runner: the scenarios of a roost, each on the machines that have what it needs.
GATERUN      = $(GO) run -ldflags '$(LDFLAGS)' ./internal/dev/gaterun
# The unix systems make cross builds and vets for, and the tag sets it vets: both, or testhooks alone, as CI's build
# jobs do, since lint vets the untagged set on linux and it differs from the tagged one only in the release files.
CROSS_OS    ?= linux darwin freebsd netbsd openbsd
CROSSVET    ?= both

# Tests spend much of their time collecting short-lived garbage, so test lets more of it gather between collections. A
# test that measures peak memory sets its own. race keeps Go's setting: the detector's memory is many times a test's own.
test test-release: export GOGC ?= 400

.PHONY: all build check test test-release test-fast test-full test-v reaper race fuzz fmt lint cross spdx gate gate-ci \
	scenarios journeys emulation times public-documents clean help

all: build

## check: lint, spdx, test, race, and every scenario of the test roost
check: lint spdx test race scenarios

## build: the tyto binary, ./tyto, stamped with its version (plain go build falls back to Go's VCS stamp)
build:
	$(GO) build -ldflags '$(LDFLAGS)' -o tyto .

## test: run all tests, with the testhooks build tag the tool suites need, then without it, as the release build is
## compiled, only the tests that the tag leaves out of the build and those RELEASEALSO names (make test-release); the
## slow packages run in shards. It trusts Go's test cache, which cannot see files outside the module, subprocesses or
## the network: COUNT=1 bypasses it, and make gate is the run before a merge that does. The timeout covers the root
## package's release builds on a loaded runner
test:
	$(if $(JSONDIR),mkdir -p $(JSONDIR))
	$(SHARD) $(PARTARG) $(call JSONOUT,test-hooks) -- -tags testhooks -timeout 20m $(TESTFLAGS)
	$(RELEASEPASS)

## test-release: test's untagged pass alone: the tests the tag leaves out of the build, and those RELEASEALSO names
test-release:
	$(if $(JSONDIR),mkdir -p $(JSONDIR))
	$(RELEASEPASS)

## test-fast: the quick lane, tests that do not skip under -short, with the testhooks tag and again without it
test-fast:
	$(GO) test -short -tags testhooks ./...
	$(GO) test -short ./...

## test-full: the release run: every test, never cached, with the testhooks tag under the race detector, then again without
## the tag, both sharded; then one unsharded tagged run of the whole tree in a shuffled order, which the shards' fixed
## split of a package's tests would hide an order dependence from
test-full:
	$(SHARD) -- -tags testhooks -race -timeout 40m -count=1
	$(SHARD) -- -count=1
	$(GO) test -tags testhooks -count=1 -shuffle=on ./...

## test-v: verbose tests; narrow with RUN=<test name pattern> and/or PKG=./testing/stubbmc
test-v:
	$(GO) test -tags testhooks -v -run '$(RUN)' $(or $(PKG),./...)

## reaper: the tests of the packages that run QEMU, with the testhooks build tag and every program run under the reaper
## that every system but Linux runs it under, so that a Linux run tests that path too
reaper:
	TYTO_TEST_REAPER=1 $(GO) test -tags testhooks -timeout 20m $(TESTFLAGS) ./internal/qemu ./machine/vm ./emulated ./serve \
		./node ./node/e2e

## race: tests under the race detector, with the testhooks build tag, of the packages whose test binaries start goroutines
## and RACESKIP does not name, and those RACEALSO names, sharded as test is; the timeout covers the slowest
## package, the sanitizer's, under the detector. PART=k/N runs one balanced part of N, as CI does in N jobs
race:
	$(if $(JSONDIR),mkdir -p $(JSONDIR))
	$(SHARD) $(PARTARG) -race-needs-go $(addprefix -skip ,$(RACESKIP)) $(addprefix -also ,$(RACEALSO)) \
		$(call JSONOUT,race) -- -tags testhooks -race -timeout 40m $(TESTFLAGS)

## fuzz: run each fuzz target, with the testhooks build tag, for FUZZTIME (default 30s); CI runs only their seed
## corpora, as tests
fuzz:
	@failed=""; pkgs=$$($(GO) list ./...) || exit 1; for pkg in $$pkgs; do \
		list=$$($(GO) test -tags testhooks -list '^Fuzz' $$pkg) || { echo "fuzz: cannot list $$pkg"; exit 1; }; \
		for target in $$(grep '^Fuzz' <<<"$$list" || true); do \
			echo "$$pkg $$target"; \
			$(GO) test -tags testhooks -run '^$$' -fuzz "^$$target$$" -fuzztime $(FUZZTIME) $$pkg || \
				failed="$$failed $$pkg.$$target"; \
		done; \
	done; \
	if [ -n "$$failed" ]; then echo "fuzz failures:$$failed"; exit 1; fi

## fmt: rewrite files with the configured formatters (gofmt)
fmt:
	$(GO) run $(GOLANGCI) fmt

## lint: golangci-lint (.golangci.yml): staticcheck, govet, errcheck, gosec, gocritic, forbidigo, and gofmt, over the files of
## both builds
lint:
	$(GO) run $(GOLANGCI) run
	$(GO) run $(GOLANGCI) run --build-tags testhooks

## cross: every package builds and vets, tests included, on each unix the code targets (CROSS_OS, all of them by
## default; CI's build jobs name one each), in both tag sets (CROSSVET=testhooks vets the tagged set alone). One
## architecture serves: no file of tyto's own is constrained by architecture, and the release binary is built for each
## in CI
cross:
	@set -e; for os in $(CROSS_OS); do for tags in '' testhooks; do \
		echo "cross: $$os $$tags"; export GOOS=$$os GOARCH=amd64; \
		$(GO) build -tags "$$tags" ./...; \
		if [ '$(CROSSVET)' = both ] || [ -n "$$tags" ]; then $(GO) vet -tags "$$tags" ./...; fi; \
	done; done

## spdx: every .go file carries the BSD-3-Clause SPDX header
spdx:
	scripts/check-spdx.sh

## gate-ci: the gate over every gates file CI judges, as CI runs it; FROM=<file> as for gate
gate-ci:
	@$(MAKE) --no-print-directory gate GATES='$(CIGATES)'

## gate: the gate before a merge: every suite sharded and run once (-count=1), the scenarios the gates files' case lines
## name run on tyto's own test roost, and then the cases of each gates file checked against both, all of them before it fails
## (GATES="a.txt b.txt" names several files, tools.txt by default); a run that fails first lists every test and package it
## failed, gate case or not. ROOST=<dir> runs only the case lines, on that roost's
## scenarios of those names: a case whose scenarios it lacks is pending, the Go cases are not run, only a failure fails;
## it then lists the scenarios that passed, what each pending case lacks, and the scenarios no gates file names.
## FROM=<file> judges the Go cases from a run already made instead of running the suites again: the go test -json of
## every package with the testhooks tag, uncached, as make test COUNT=1 JSONDIR=<dir> leaves in <dir>/test-hooks.json
gate:
	@tmp=$$(mktemp -d '$(or $(TMPDIR),/tmp)/gate.XXXXXX') || exit 1; trap 'rm -rf -- "$$tmp"' EXIT; rc=0; \
	names=$$($(GATECHECK) -names $(GATES)) || exit 2; \
	if [ -n '$(ROOST)' ] && [ -n '$(FROM)' ]; then echo 'gate: ROOST runs no Go cases, so FROM has none to judge'; exit 2; fi; \
	if [ -n '$(ROOST)' ]; then \
		rev='$(call ROOST_REVISION,$(ROOST))'; \
		$(GO) run . roost check --roost-revision "$$rev" '$(ROOST)' || exit 2; \
		test -n "$$names" || { echo 'gate: the gates files name no scenario to run on ROOST'; exit 2; }; \
		$(GATERUN) -json -roost-revision "$$rev" -roost '$(abspath $(ROOST))' $$names > "$$tmp/scen.jsonl" || exit 1; \
		for g in $(GATES); do $(GATECHECK) -external -scenarios "$$tmp/scen.jsonl" "$$g" || rc=1; done; \
		$(GATECHECK) -survey -roost '$(abspath $(ROOST))' -scenarios "$$tmp/scen.jsonl" $(GATES) || rc=1; \
	else \
		run='$(FROM)'; \
		if [ -z "$$run" ]; then run=$$tmp/run.json; \
			$(SHARD) -json -- -tags testhooks -count=1 -timeout 20m > "$$run" || { rc=1; $(GATECHECK) -failed < "$$run"; }; fi; \
		: > "$$tmp/scen.jsonl"; \
		if [ -n "$$names" ]; then $(GATERUN) -json -roost-revision '$(call ROOST_REVISION,testing/roost)' \
			-roost testing/roost $$names > "$$tmp/scen.jsonl" || rc=1; fi; \
		for g in $(GATES); do $(GATECHECK) -scenarios "$$tmp/scen.jsonl" "$$g" < "$$run" || rc=1; done; \
	fi; exit $$rc

## scenarios: every scenario of a roost on its machines, ROOST=<dir>, tyto's own test roost without it: each scenario runs on
## every machine that has what it needs, and a scenario that applies to no machine, or a roost with none, fails; the lines
## it prints say pass, fail or n/a for each scenario and machine. HOST=vm runs only the journey scenarios, each node
## running its computer's host as a virtual machine of the program TYTO_TEST_QEMU names (exit 2 where it is not an
## executable), booted from the test guest built from the kernel that scripts/guest-kernel.sh fetches into KERNELDIR, the
## run bounded by VMTIMEOUT; any other HOST is refused. EMULATE=bmc runs only the EMULATED scenarios, the BMC of each node
## the firmware image TYTO_TEST_BMC_IMAGE names, run by the ARM program TYTO_TEST_QEMU_ARM names (exit 2 where either is
## missing), with the settings of testing/emulation, one boot for each machine of the emulated roost, bounded by EMUTIMEOUT;
## not with HOST
scenarios: export ROOST := $(or $(ROOST),testing/roost)
scenarios:
	@case '$(HOST)' in ''|vm) ;; *) echo 'scenarios: HOST is vm, or none'; exit 2;; esac
	@if [ '$(HOST)' = vm ]; then test -f "$$TYTO_TEST_QEMU" -a -x "$$TYTO_TEST_QEMU" || \
		{ echo 'scenarios: HOST=vm needs TYTO_TEST_QEMU to name the QEMU program'; exit 2; }; fi
	@case '$(EMULATE)' in ''|bmc) ;; *) echo 'scenarios: EMULATE is bmc, or none'; exit 2;; esac
	@if [ '$(EMULATE)' = bmc ]; then test -z '$(HOST)' || { echo 'scenarios: EMULATE=bmc runs with no HOST'; exit 2; }; \
		test -f "$$TYTO_TEST_QEMU_ARM" -a -x "$$TYTO_TEST_QEMU_ARM" -a -f "$$TYTO_TEST_BMC_IMAGE" || \
		{ echo 'scenarios: EMULATE=bmc needs TYTO_TEST_QEMU_ARM to name the QEMU program and TYTO_TEST_BMC_IMAGE the image'; \
		exit 2; }; fi
	@ls "$$ROOST"/machines/*.yaml >/dev/null 2>&1 || { echo 'scenarios: the roost ROOST names holds no machines'; exit 2; }
	@ls "$$ROOST"/scenarios/*.yaml >/dev/null 2>&1 || { echo 'scenarios: the roost ROOST names holds no scenarios'; exit 2; }
	$(GO) run . roost check --roost-revision '$(call ROOST_REVISION,$(ROOST))' "$$ROOST"
	$(if $(HOST),$(GUESTKERNEL)) $(GATERUN) -roost-revision '$(call ROOST_REVISION,$(ROOST))' \
		-roost "$$(cd "$$ROOST" && pwd)" $(if $(HOST),-vm "$$TYTO_TEST_QEMU" -timeout $(VMTIMEOUT) $(JOURNEYS)) \
		$(if $(EMULATE),-emulate "$$TYTO_TEST_QEMU_ARM" -image "$$TYTO_TEST_BMC_IMAGE" -emulation testing/emulation \
		-timeout $(EMUTIMEOUT) $(EMULATED))

## journeys: the host journeys, which boot a guest in the virtual machine of the program TYTO_TEST_QEMU names (exit 2 where
## it is not an executable), judged against testing/gates/host-vm.txt, then the journey scenarios on that host. The guest
## is built from the kernel that scripts/guest-kernel.sh unpacks into KERNELDIR, and a failed fetch ends the run unjudged;
## TYTO_TEST_RECORD=<dir> writes each run's recordings there
journeys:
	@test -f "$$TYTO_TEST_QEMU" -a -x "$$TYTO_TEST_QEMU" || \
		{ echo 'journeys: TYTO_TEST_QEMU must name the QEMU program'; exit 2; }
	@scripts/quiet-host.sh journeys
	@tmp=$$(mktemp -d '$(or $(TMPDIR),/tmp)/journeys.XXXXXX') || exit 1; trap 'rm -rf -- "$$tmp"' EXIT; rc=0; \
	$(GUESTKERNEL) { $(GO) test -tags testhooks -count=1 -timeout 30m -json -run '^TestHost' ./node/e2e > "$$tmp/run.json" || \
		{ rc=1; $(GATECHECK) -failed < "$$tmp/run.json" || :; }; } || exit 2; \
	$(GATECHECK) testing/gates/host-vm.txt < "$$tmp/run.json" || rc=1; \
	test $$rc -eq 0 || exit $$rc; \
	$(MAKE) scenarios HOST=vm

## emulation: the live tests of the emulated controller, which boot firmware in the ARM program TYTO_TEST_QEMU_ARM names,
## one package at a time, judged against testing/gates/emulated-live.txt, then the EMULATED scenarios. JOURNEY=sdk runs the
## journeys of the SDK image (TYTO_TEST_BMC_IMAGE) and the scenarios, JOURNEY=catalina those of the second board's image
## (TYTO_TEST_CATALINA_IMAGE), JOURNEY=two those of two controllers; without it, all, which needs both images. A journey
## judges the suite of its name, and one the gates file has none of is refused. The live tests are those named TestLive* or
## TestEmulatedLive*, and each skips without its image; TYTO_TEST_RECORD=<dir> keeps each one's console there
emulation:
	@case '$(JOURNEY)' in ''|sdk|catalina|two) ;; *) echo 'emulation: JOURNEY is sdk, catalina, two, or none'; exit 2;; esac
	@scripts/quiet-host.sh emulation
	@test -f "$$TYTO_TEST_QEMU_ARM" -a -x "$$TYTO_TEST_QEMU_ARM" || \
		{ echo 'emulation: TYTO_TEST_QEMU_ARM must name the QEMU program'; exit 2; }
	@case '$(JOURNEY)' in ''|sdk) test -f "$$TYTO_TEST_BMC_IMAGE" || \
		{ echo 'emulation: TYTO_TEST_BMC_IMAGE must name the SDK image'; exit 2; };; esac
	@case '$(JOURNEY)' in ''|catalina) test -f "$$TYTO_TEST_CATALINA_IMAGE" || \
		{ echo 'emulation: TYTO_TEST_CATALINA_IMAGE must name the image of the second board'; exit 2; };; esac
	@suite=$$(echo '$(JOURNEY)' | tr a-z A-Z); test -z "$$suite" || grep -q "^$$suite " $(LIVEGATES) || \
		{ echo 'emulation: $(LIVEGATES) names no case of the journey $(JOURNEY)'; exit 2; }
	@tmp=$$(mktemp -d '$(or $(TMPDIR),/tmp)/emulation.XXXXXX') || exit 1; trap 'rm -rf -- "$$tmp"' EXIT; rc=0; \
	suite=$$(echo '$(JOURNEY)' | tr a-z A-Z); \
	pkgs=$$($(GATECHECK) -packages $(LIVEGATES)) || exit 2; \
	$(if $(filter catalina two,$(JOURNEY)),unset TYTO_TEST_BMC_IMAGE;,$(GUESTKERNEL)) \
	{ $(GO) test -tags testhooks -count=1 -p 1 -timeout $(LIVETIMEOUT) -json -run '^Test(Emulated)?Live' $$pkgs \
		> "$$tmp/run.json" || { rc=1; $(GATECHECK) -failed < "$$tmp/run.json" || :; }; } || exit 2; \
	$(GATECHECK) $${suite:+-suite $$suite} $(LIVEGATES) < "$$tmp/run.json" || rc=1; \
	exit $$rc
	$(if $(filter catalina two,$(JOURNEY)),,$(MAKE) scenarios EMULATE=bmc)

## times: rewrite the recorded test times that balance the shards and parts of test and race, from a run of every test;
## FROM=<file> takes them from a run already made instead, the test-hooks.json of a CI unit run's test-timings artifact
times:
	$(SHARD) $(if $(FROM),-record-from $(FROM),-record -- -tags testhooks -count=1)

## public-documents: rebuild the pinned public documents from an unpacked DMTF Redfish publication, DSP8010=<dir>,
## keeping the file's header; the checksum the tests pin then changes with it (SHA256SUM='shasum -a 256' on macOS)
public-documents:
	@test -d '$(DSP8010)/json-schema' && test -d '$(DSP8010)/registries' || { echo 'set DSP8010'; exit 1; }
	set -o pipefail; { grep '^#' $(PUBDOCS); $(SHA256SUM) '$(DSP8010)'/json-schema/*.json '$(DSP8010)'/registries/*.json | \
		cut -d' ' -f1 | LC_ALL=C sort -u; } > $(PUBDOCS).new && mv $(PUBDOCS).new $(PUBDOCS)

## clean: remove the built binary and the test cache
clean:
	rm -rf ./tyto
	$(GO) clean -testcache

## help: list targets
help:
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/^## //'
