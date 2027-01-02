# What CI runs (.github/workflows), and more. Plain `make` only builds, as CodeQL's autobuild runs it; `make check` runs all
# that CI does but what needs a container, a virtual machine or firmware.

SHELL       := bash
GO          ?= go
GOLANGCI    ?= github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0
GATES       ?= testing/gates/tools.txt
# The gates files CI judges, which make gate-ci runs.
CIGATES     := $(addprefix testing/gates/,tools.txt replay.txt model.txt telemetry.txt ipmi.txt host.txt emulated.txt)
# The container engine: docker or nerdctl.
ENGINE      ?= docker
FUZZTIME    ?= 30s
# The packages whose tests run in several processes at once, each as -shard PACKAGE=COUNT, and the recorded times the split
# is balanced by (make times rewrites them). The rest run in one process. A package runs in no more processes at once
# than the machine has CPUs. testing/clients runs as a process of its own, so that its long build of a pinned client
# starts first, by its recorded time, rather than at the alphabetical tail of the rest.
SHARDED     := ./node=2 ./node/e2e=3 ./testing/clients=1
SHARDS      := $(addprefix -shard ,$(SHARDED))
TIMES       := internal/dev/shard/times.txt
SHARD        = $(GO) run ./internal/dev/shard -go '$(GO)' $(SHARDS) -times $(TIMES)
# The packages race leaves out though their test binaries start goroutines, because the concurrency they exercise does not
# matter. Packages whose test binaries start none are left out unlisted, but every e2e package is listed here or in
# RACEALSO, or race does not start. ingest/recorded and ingest/generate start none of their own, and
# their tests run one at a time (generate's one goroutine only stands in for a failing test). scenario starts none either;
# testing/roostrun races whole scenarios run at once. internal/command/e2e and nodeapi/e2e: their nodes only answer a test
# beside them, and node, node/e2e, serve and compare race them. The root package: what it waits for is go build and the
# program built, which are not built for the detector. internal/roostcheck, internal/command, node/blueprint, ingest/replica,
# operator/graph, internal/dev/gatecheck and internal/dev/gaterun: they build packages that start goroutines, and run at most a
# machine's own loop, or a node or a scenario that answers them alone, which machine, node, node/e2e and testing/roostrun race.
RACESKIP     = ./ingest/recorded ./ingest/generate ./scenario ./internal/command/e2e ./nodeapi/e2e . ./internal/roostcheck \
	./internal/command ./node/blueprint ./ingest/replica ./operator/graph ./internal/dev/gatecheck ./internal/dev/gaterun
# The packages race runs with -short. testing/clients: the tests that build the pinned bmclib or install redfishtool, which run
# programs of their own.
RACESHORT    = ./testing/clients
# The packages race runs though it would not choose them: the e2e packages whose tests exercise concurrency themselves.
# node/e2e: clients and operators at once on a node whose machine moves, resets and changes level under them.
# controller/e2e: many clients beside log reads and clock steps, and writes queued behind one held.
RACEALSO     = ./node/e2e ./controller/e2e
# test's untagged pass: the tests the tag leaves out of the build, which -untagged-only finds. A file that only the release
# build compiles (built !testhooks) is exercised by them alone, as scripts/release-mutants.sh proves.
RELEASEPASS  = $(SHARD) $(PARTARG) -untagged-only testhooks $(call JSONOUT,test-plain) \
	-- -timeout 20m $(TESTFLAGS)
# JSONDIR=<dir> also keeps each run's events as go test -json in that directory, for their times.
JSONOUT      = $(if $(JSONDIR),-json-out $(JSONDIR)/$(1).json)
# The same for a target that runs go test itself. Call keep ends the command: $(call keep,NAME).
JSONDIR     ?=
asjson       = $(if $(JSONDIR),-json)
keep         = $(if $(JSONDIR),| $(GO) run github.com/sineferro/libhootl/cmd/timings record $(JSONDIR)/$(1).json)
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
# The version stamp, read from git when a target uses it; empty where neither git nor the archive says it, which leaves
# the version to Go's build information.
VERSION      = $(shell scripts/version.sh 2>/dev/null)
LDFLAGS      = -X main.stamped=$(VERSION)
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
# The scenarios that run on a node whose BMC is the SDK image in an emulator, as well as on the simulated controller: the
# lines of EMULATEDLIST that are a name alone, in its order. The list says why each other scenario is left off.
EMULATEDLIST = testing/gates/emulated-scenarios.list
EMULATED     = $(shell sed -n '/^[A-Za-z0-9][A-Za-z0-9._-]*$$/p' $(EMULATEDLIST))
# How long those scenarios may take: a boot of up to 10m for each of host and host-on, then for each of the six runs on
# them up to 6m to bring the machine and the firmware to its start and 3m for its steps. A firmware lost between two fails
# the machine's others without waiting it out again.
EMUTIMEOUT  ?= 75m
# The gate cases that only the live tests of the emulated controller carry.
LIVEGATES    = testing/gates/emulated-live.txt
# The variables that name the images each journey of the live tests boots. Without JOURNEY, those of LIVEJOURNEYS run.
IMAGE.sdk           = TYTO_TEST_BMC_IMAGE
IMAGE.sdk-emulated  = $(IMAGE.sdk)
IMAGE.sdk-power     = $(IMAGE.sdk)
IMAGE.sdk-flash     = $(IMAGE.sdk)
IMAGE.sdk-espi      = $(IMAGE.sdk)
IMAGE.sdk-scenarios = $(IMAGE.sdk)
IMAGE.catalina      = TYTO_TEST_CATALINA_IMAGE
IMAGE.romulus       = TYTO_TEST_ROMULUS_IMAGE
IMAGE.gb200nvl      = TYTO_TEST_GB200NVL_IMAGE
IMAGE.cpld          = TYTO_TEST_CATALINA_CPLD_IMAGE
LIVEJOURNEYS = sdk catalina romulus gb200nvl cpld
# The parts of the journey sdk, each a JOURNEY too: together they are the whole of it.
SDKPARTS     = sdk-emulated sdk-power sdk-flash sdk-espi sdk-scenarios
# The suites of LIVEGATES each journey runs the packages of and judges; sdk-scenarios runs no Go test.
SUITES.sdk          = $(foreach p,$(SDKPARTS),$(SUITES.$p))
SUITES.sdk-emulated = SDK-EMULATED
SUITES.sdk-power    = SDK-POWER
SUITES.sdk-flash    = SDK-FLASH
SUITES.sdk-espi     = SDK-ESPI
SUITES.catalina     = CATALINA
SUITES.romulus      = ROMULUS
SUITES.gb200nvl     = GB200NVL
SUITES.cpld         = CPLD
# The live tests a journey runs of its packages: all, but for the three parts whose tests boot the same image in one package.
LIVERUN.sdk-power = ^TestEmulatedLive$$
LIVERUN.sdk-flash = ^TestEmulatedLiveClockAndFlash$$
LIVERUN.sdk-espi  = ^TestEmulatedLive(ESPI|Chipset)$$
LIVERUN      = $(or $(LIVERUN.$(JOURNEY)),^Test(Emulated)?Live)
LIVESUITES   = $(addprefix -suite ,$(SUITES.$(JOURNEY)))
LIVEIMAGES   = $(if $(JOURNEY),$(IMAGE.$(JOURNEY)),$(foreach j,$(LIVEJOURNEYS),$(IMAGE.$j)))
# The images hidden from a run of one journey, as a live test runs wherever its image is named.
OTHERIMAGES  = $(if $(JOURNEY),$(filter-out $(LIVEIMAGES),$(foreach j,$(LIVEJOURNEYS),$(IMAGE.$j))))
# Set where the scenarios run: on the SDK image, after its live tests.
WITHSCENARIOS = $(filter sdk sdk-scenarios,$(or $(JOURNEY),sdk))
# How long the live tests of one package may take: the bound that catches a hung package, not the sum of its waits' own
# bounds. A whole journey took some 29m on the SDK image and 10m on the second board's on a loaded machine; each bound is
# well above that and below the job's own.
LIVETIMEOUT ?= $(if $(JOURNEY),$(if $(filter sdk%,$(JOURNEY)),40m,20m),90m)
# The scenario runner: the scenarios of a roost, each on the machines that have what it needs.
GATERUN      = $(GO) run -ldflags '$(LDFLAGS)' ./internal/dev/gaterun
# The unix systems make cross builds and vets for, and the tag sets it vets: both, or testhooks alone, as CI
# does, since lint vets the untagged set on linux and it differs from the tagged one only in the release files.
CROSS_OS    ?= linux darwin freebsd netbsd openbsd
CROSSVET    ?= both
# What a release has a binary for.
PLATFORMS   ?= linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 freebsd/amd64 netbsd/amd64 openbsd/amd64

# Tests spend much of their time collecting short-lived garbage, so test lets more of it gather between collections. A
# test that measures peak memory sets its own. race keeps Go's setting: the detector's memory is many times a test's own.
test test-release: export GOGC ?= 400
# What make profile runs, and where it puts the CPU profiles. PROFILE_BENCH=<packages> also profiles the benchmarks of those.
PROFILE       ?= ./...
PROFILE_BENCH ?=
PROFILEDIR    ?= local/profile

.PHONY: all build check test test-release test-fast test-full test-v reaper race fuzz fmt lint lint-config cross \
	spdx gate gate-ci scenarios journeys emulation times dist licenses test-container test-image-names test-docs-alone test-action \
	verdict container clean help

all: build

## check: all that CI runs but what needs a container, a virtual machine or firmware, with no test result from the cache, and
## every scenario of the test roost
check: COUNT := 1
check: JSONDIR := local/check
check: FROM := local/check/test-hooks.json
# A client that cannot be fetched fails its tests, as in CI, which would skip without it.
check: export TYTO_TEST_FETCH := 1
# So that dist takes a work tree with changes, whose version ends in -dirty.
check: export STAMP = $(VERSION)
check: lint lint-config spdx test-image-names test-docs-alone test-action test gate-ci reaper race cross dist licenses scenarios
	@echo 'check: passed. CI also runs, and this did not:'
	@[ -n "$$TYTO_TEST_IPMITOOL" ] || command -v ipmitool > /dev/null || \
		echo '  the test with ipmitool  there is none here'
	@echo '  make test-container     needs docker, or nerdctl by ENGINE=nerdctl. CI runs it on arm64 too'
	@echo '  make journeys           needs a QEMU, as TYTO_TEST_QEMU'
	@echo '  make emulation          needs a QEMU and firmware images, as TYTO_TEST_QEMU_ARM and the names in its help'
	@echo '  make profile            measures where the CPU time of the tests goes, and judges nothing'
	@echo '  the action, action.yml, used in a job of GitHub, where make test-action has a stand-in for that'
	@echo '  integration.yml         needs checkouts of owlet, cuckoo, updraft and parliament: scripts/check-owlet.sh and so on'
	@echo '  make verdict            judges how the other jobs of a run ended'

# gate-ci judges the run that test makes here.
ifneq ($(filter check,$(MAKECMDGOALS)),)
gate-ci: | test
endif

## build: the tyto binary, ./tyto, stamped with its version (plain go build falls back to Go's VCS stamp)
build:
	$(GO) build -ldflags '$(LDFLAGS)' -o tyto .

# go test takes the profile of one package at a time. Each is named after its package, with __ for each slash.
## profile: a CPU profile of the tests of each package, and of the benchmarks of PROFILE_BENCH, into local/profile
.PHONY: profile
profile:
	@mkdir -p $(PROFILEDIR)/tests $(PROFILEDIR)/benchmarks; \
	module=$$($(GO) list -m) || exit 1; failed=""; \
	take() { kind=$$1; pkg=$$2; shift 2; name=$${pkg#"$$module"}; name=$${name#/}; name=$${name:-$${module##*/}}; \
		$(GO) test -tags testhooks -timeout 20m -count=1 "$$@" \
			-cpuprofile $(PROFILEDIR)/$$kind/$${name//\//__}.pb.gz -o $(PROFILEDIR)/test.bin $$pkg || \
			failed="$$failed $$pkg"; }; \
	tested=$$($(GO) list -tags testhooks -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' $(PROFILE)) || exit 1; \
	for pkg in $$tested; do take tests $$pkg; done; \
	if [ -n "$(PROFILE_BENCH)" ]; then \
		measured=$$($(GO) list $(PROFILE_BENCH)) || exit 1; \
		for pkg in $$measured; do take benchmarks $$pkg -run '^$$' -bench .; done; \
	fi; \
	if [ -n "$$failed" ]; then echo "profile: failed:$$failed"; exit 1; fi

## test: run all tests, with the testhooks build tag the tool suites need, then without it, as the release build is
## compiled, only the tests that the tag leaves out of the build (make test-release); the slow
## packages run in shards. It trusts Go's test cache, which cannot see files outside the module, subprocesses or
## the network: COUNT=1 bypasses it, and make gate is the run before a merge that does. The timeout covers the root
## package's release builds on a loaded runner
test:
	$(if $(JSONDIR),mkdir -p $(JSONDIR))
	$(SHARD) $(PARTARG) $(call JSONOUT,test-hooks) -- -tags testhooks -timeout 20m $(TESTFLAGS)
	$(RELEASEPASS)

## test-release: test's untagged pass alone: the tests the tag leaves out of the build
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

## test-v: verbose tests; narrow with RUN=<test name pattern> and/or PKG=./view/https
test-v:
	$(GO) test -tags testhooks -v -run '$(RUN)' $(or $(PKG),./...)

## reaper: the tests of the packages that run QEMU, with the testhooks build tag and every program run under the reaper
## that every system but Linux runs it under, so that a Linux run tests that path too. Of node/e2e only the tests of a
## host run, as no other starts a program there; one that does must be named TestHost*
reaper:
	set -o pipefail; TYTO_TEST_REAPER=1 $(GO) test $(asjson) -tags testhooks -timeout 20m $(TESTFLAGS) \
		./internal/qemu ./machine/vm ./emulated ./serve ./node \
		$(call keep,reaper)
	set -o pipefail; TYTO_TEST_REAPER=1 $(GO) test $(asjson) -tags testhooks -timeout 20m $(TESTFLAGS) \
		-run '^TestHost' ./node/e2e \
		$(call keep,reaper-host)

## race: tests under the race detector, with the testhooks build tag, of the packages whose test binaries start goroutines
## and RACESKIP does not name, and those RACEALSO names, sharded as test is; the timeout covers the slowest
## package under the detector. PART=k/N runs one balanced part of N
race:
	$(if $(JSONDIR),mkdir -p $(JSONDIR))
	$(SHARD) $(PARTARG) -race-needs-go $(addprefix -skip ,$(RACESKIP)) $(addprefix -also ,$(RACEALSO)) \
		$(addprefix -short ,$(RACESHORT)) \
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

## lint-config: the configuration of golangci-lint has only what its schema knows. It needs the network
lint-config:
	$(GO) run $(GOLANGCI) config verify

## cross: every package builds and vets, tests included, on each unix the code targets (CROSS_OS, all of them by
## default; CI leaves out linux, which its tests and lint build), in both tag sets (CROSSVET=testhooks vets the tagged set
## alone). One architecture serves: no file of tyto's own is constrained by architecture, and the release binary is built for each
## in CI
cross:
	@set -e; for os in $(CROSS_OS); do for tags in '' testhooks; do \
		echo "cross: $$os $$tags"; export GOOS=$$os GOARCH=amd64; \
		$(GO) build -tags "$$tags" ./...; \
		if [ '$(CROSSVET)' = both ] || [ -n "$$tags" ]; then $(GO) vet -tags "$$tags" ./...; fi; \
	done; done

## spdx: every source file names its license
spdx:
	set -o pipefail; $(GO) test $(asjson) -count=1 -run '^TestEveryFileNamesItsLicense$$' . $(call keep,spdx)

## gate-ci: the gate over every gates file CI judges, as CI runs it; FROM=<file> as for gate
gate-ci:
	@$(MAKE) --no-print-directory gate GATES='$(CIGATES)' FROM='$(FROM)'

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
		test -n '$(EMULATED)' || { echo 'scenarios: $(EMULATEDLIST) names no scenario to run'; exit 2; }; \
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

## journeys: the host journeys and the guest's own boot test, which boot a guest in the virtual machine of the program
## TYTO_TEST_QEMU names (exit 2 where it is not an executable), judged against testing/gates/host-vm.txt, where a skip fails,
## then the journey scenarios on that host. The guest is built from the kernel that scripts/guest-kernel.sh unpacks into
## KERNELDIR, and a failed fetch ends the run unjudged; TYTO_TEST_RECORD=<dir> writes each run's recordings there
journeys:
	@test -f "$$TYTO_TEST_QEMU" -a -x "$$TYTO_TEST_QEMU" || \
		{ echo 'journeys: TYTO_TEST_QEMU must name the QEMU program'; exit 2; }
	@scripts/quiet-host.sh journeys
	@tmp=$$(mktemp -d '$(or $(TMPDIR),/tmp)/journeys.XXXXXX') || exit 1; trap 'rm -rf -- "$$tmp"' EXIT; rc=0; \
	$(GUESTKERNEL) { $(GO) test -tags testhooks -count=1 -p 1 -timeout 30m -json \
		-run '^(TestHost.*|TestBoot)$$' ./node/e2e ./testing/guest > "$$tmp/run.json" || \
		{ rc=1; $(GATECHECK) -failed < "$$tmp/run.json" || :; }; } || exit 2; \
	$(if $(JSONDIR),mkdir -p '$(JSONDIR)' && cp "$$tmp/run.json" '$(JSONDIR)/journeys.json';) \
	$(GATECHECK) testing/gates/host-vm.txt < "$$tmp/run.json" || rc=1; \
	test $$rc -eq 0 || exit $$rc; \
	$(MAKE) scenarios HOST=vm

## emulation: the live tests of the emulated controller, which boot firmware in the ARM program TYTO_TEST_QEMU_ARM names,
## one package at a time, judged against testing/gates/emulated-live.txt, then the EMULATED scenarios. JOURNEY=sdk runs the
## journeys of the SDK image (TYTO_TEST_BMC_IMAGE) and the scenarios, and JOURNEY=sdk-emulated, sdk-power, sdk-flash,
## sdk-espi and sdk-scenarios its parts: the emulator's own packages, the node's power, clock with flash, and eSPI bus with the
## chipset's flash, which needs an emulator that has the bus, and the scenarios.
## JOURNEY=catalina runs those of the second board's image (TYTO_TEST_CATALINA_IMAGE), JOURNEY=romulus the update of a
## host's flash (TYTO_TEST_ROMULUS_IMAGE), JOURNEY=gb200nvl that of a device over PLDM (TYTO_TEST_GB200NVL_IMAGE),
## JOURNEY=cpld that of a CPLD, on a later image of the second board (TYTO_TEST_CATALINA_CPLD_IMAGE); without it, all,
## which needs those five images. scripts/fetch-emulation.sh fetches the QEMU and the images that CI runs. A journey runs the
## packages of its own suites of the gates file, and judges those alone. The live tests are those named TestLive* or
## TestEmulatedLive*, and each skips without its image; TYTO_TEST_RECORD=<dir> keeps each one's console there, and with
## TYTO_TEST_TRACE_I2C=1 the I2C trace of the device over PLDM. The one that waits for the second board's firmware to ask its
## peer, which the image does not, runs only with TYTO_TEST_HMC_ASKS=1
emulation:
	@test -n '$(LIVEIMAGES)' || { echo 'emulation: JOURNEY is one of $(LIVEJOURNEYS) $(SDKPARTS), or none'; exit 2; }
	@scripts/quiet-host.sh emulation
	@test -f "$$TYTO_TEST_QEMU_ARM" -a -x "$$TYTO_TEST_QEMU_ARM" || \
		{ echo 'emulation: TYTO_TEST_QEMU_ARM must name the QEMU program'; exit 2; }
	@for v in $(LIVEIMAGES); do test -f "$${!v}" || { echo "emulation: $$v must name the journey's image"; exit 2; }; done
	@test '$(JOURNEY)' != sdk-scenarios || exit 0; \
	tmp=$$(mktemp -d '$(or $(TMPDIR),/tmp)/emulation.XXXXXX') || exit 1; trap 'rm -rf -- "$$tmp"' EXIT; rc=0; \
	pkgs=$$($(GATECHECK) -packages $(LIVESUITES) $(LIVEGATES)) || exit 2; \
	$(if $(OTHERIMAGES),unset $(OTHERIMAGES);) \
	$(GO) test -tags testhooks -count=1 -p 1 -timeout $(LIVETIMEOUT) -json -run '$(LIVERUN)' $$pkgs \
		> "$$tmp/run.json" || { rc=1; $(GATECHECK) -failed < "$$tmp/run.json" || :; }; \
	$(if $(JSONDIR),mkdir -p '$(JSONDIR)' && cp "$$tmp/run.json" '$(JSONDIR)/emulation$(if $(JOURNEY),-$(JOURNEY)).json';) \
	$(GATECHECK) $(LIVESUITES) $(LIVEGATES) < "$$tmp/run.json" || rc=1; \
	exit $$rc
	$(if $(WITHSCENARIOS),$(MAKE) scenarios EMULATE=bmc)

## emulation-JOURNEY: make emulation JOURNEY=<journey>, as a target of its own, so that one make runs several journeys, some at
## the same time (make -k -j2 -O emulation-romulus emulation-cpld), and names each that failed. An emulated board has two
## processors, so two journeys side by side take four
emulation-%:
	@$(MAKE) --no-print-directory emulation JOURNEY='$*' || { echo 'the journey $* failed'; exit 1; }

## dist: the release binary, which has no test hooks, for each of PLATFORMS, into dist, each checked. STAMP is the version that
## the source has to have, as a release says it. Without it the source has to be without changes
dist:
	@set -e; version=$$(scripts/version.sh); want=$${STAMP:-$${version%-dirty}}; \
	[ "$$version" = "$$want" ] || { echo "dist: the source is $$version, and not $$want"; exit 1; }; \
	release=$$($(GO) tool -n release); \
	for p in $(PLATFORMS); do bin=dist/tyto-$${p%/*}-$${p#*/}; echo "dist: $$bin $$version"; \
		GOOS=$${p%/*} GOARCH=$${p#*/} CGO_ENABLED=0 GOFLAGS='' GOWORK=off $(GO) build -trimpath \
			-ldflags "-X main.stamped=$$version" -o "$$bin" .; \
		"$$release" check "$$bin" "$$version"; \
		scripts/check-mark.sh "$$bin"; \
	done

## licenses: the licenses of what the release binaries hold, into dist
licenses:
	mkdir -p dist
	$(GO) tool release licenses . > dist/LICENSES.txt

## test-container: the image of a release, built from what make dist licenses left in dist, runs. It is pushed nowhere.
## ENGINE=nerdctl replaces docker
test-container:
	$(ENGINE) build --build-arg VERSION=local -t local:tyto .
	@set -e; want=$$(dist/tyto-linux-$$($(GO) env GOARCH) --version); \
		ENGINE='$(ENGINE)' scripts/check-container.sh local:tyto "$${want%%$$'\n'*}"

## test-image-names: the script that says which release the image tag latest is of
test-image-names:
	scripts/test-image-names.sh

## test-docs-alone: the script that says whether a pull request changes documentation alone
test-docs-alone:
	scripts/test-docs-alone.sh

## test-action: the action of action.yml, run as GitHub would run it, on the tyto of this tree. It needs go, node, curl and jq
test-action: build
	scripts/test-action.sh ./tyto

## verdict: fail unless each word of RESULTS is success. The job ci judges the other jobs so
verdict:
	@[ -n "$$RESULTS" ] || { echo 'verdict: RESULTS is empty'; exit 1; }
	@for r in $$RESULTS; do [ "$$r" = success ] || { echo "a run ended $$r"; exit 1; }; done

## times: rewrite the recorded test times that balance the shards and parts of test and race, from a run of every test;
## FROM=<file> takes them from a run already made instead, the test-hooks.json of a CI unit run's timings-unit-tests artifact
times:
	$(SHARD) $(if $(FROM),-record-from $(FROM),-record -- -tags testhooks -count=1)

## container: an image of this work tree for this machine's architecture, as tyto:local. ENGINE=nerdctl replaces docker
container:
	GOOS=linux CGO_ENABLED=0 $(GO) build -trimpath -ldflags '-X main.stamped=$(VERSION)' \
		-o dist/tyto-linux-$$($(GO) env GOARCH) .
	$(GO) tool release licenses . > dist/LICENSES.txt
	$(ENGINE) build --build-arg VERSION='$(VERSION)' -t tyto:local .

## clean: remove the built binary and the test cache
clean:
	rm -rf ./tyto
	$(GO) clean -testcache

## help: list targets
help:
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/^## //'
