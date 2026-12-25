// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
)

// The helpers the tests of node and of its composition share, under the names the tests use.
type (
	answers       = nodetest.Answers
	bundleStep    = nodetest.BundleStep
	guardedBuffer = nodetest.GuardedBuffer
	onWire        = nodetest.OnWire
	reference     = nodetest.Reference
	reply         = nodetest.Reply
	requestRow    = nodetest.RequestRow
)

const (
	addAt               = nodetest.AddAt
	adminSecret         = nodetest.AdminSecret
	failsafe            = nodetest.Failsafe
	farID               = nodetest.FarID
	farPath             = nodetest.FarPath
	faultsAt            = nodetest.FaultsAt
	heldState           = nodetest.HeldState
	levelsHost          = admitted.LevelsSystem
	levelsImage         = admitted.LevelsImage
	levelsL1            = nodetest.LevelsL1
	levelsL2            = nodetest.LevelsL2
	levelsOne           = nodetest.LevelsOne
	levelsReset         = nodetest.LevelsReset
	levelsTwo           = nodetest.LevelsTwo
	nearID              = nodetest.NearID
	nearPath            = nodetest.NearPath
	plainLife           = nodetest.PlainLife
	plantedBare         = nodetest.PlantedBare
	plantedColon        = nodetest.PlantedColon
	plantedMark         = nodetest.PlantedMark
	plantedSystemSerial = nodetest.PlantedSystemSerial
	plantedUUID         = nodetest.PlantedUUID
	sessionFamily       = nodetest.SessionFamily
	sessionsAt          = nodetest.SessionsAt
	staleDate           = nodetest.StaleDate
	surfaceWait         = nodetest.SurfaceWait
	systemsAt           = nodetest.SystemsAt
)

var (
	bootOf          = nodetest.BootOf
	capturedDefects = nodetest.CapturedDefects
	divergences     = nodetest.Divergences
	expandsAs       = nodetest.ExpandsAs
	fanned          = nodetest.QryFanned
	feedBody        = nodetest.FeedBody
	imageOf         = nodetest.ImageOf
	importedAs      = nodetest.ImportedAs
	importedFrom    = nodetest.ImportedFrom
	importedMachine = nodetest.ImportedMachine
	pairOf          = nodetest.PairOf
	qryDump         = nodetest.QryDump
	qryEdited       = nodetest.QryEdited
	qryImport       = nodetest.QryImport
	qryProbed       = nodetest.QryProbed
	qryProbedDir    = nodetest.QryProbedDir
	qryQueries      = nodetest.QryQueries
	qryRaw          = nodetest.QryRaw
	relayDated      = nodetest.RelayDated
	relayedAs       = nodetest.RelayedAs
	servedLiteral   = nodetest.ServedLiteral
	sessionStore    = nodetest.SessionStore
	storedAs        = nodetest.StoredAs
	surfacing       = nodetest.Surfacing
	accounted       = nodetest.Accounted
	adminGet        = nodetest.AdminGet
	adminSend       = nodetest.AdminSend
	adminWant       = nodetest.AdminWant
	advancedBy      = nodetest.AdvancedBy
	advanceLater    = nodetest.AdvanceLater
	answered        = nodetest.Answered
	answeredBy      = nodetest.AnsweredBy
	answerOrClose   = nodetest.AnswerOrClose
	armed           = nodetest.Armed
	asCaptured      = nodetest.AsCaptured
	basicOf         = nodetest.BasicOf
	captured200     = nodetest.Captured200
	capturedHead    = nodetest.CapturedHead
	capturedTag     = nodetest.CapturedTag
	crawlAt         = nodetest.CrawlAt
	crawled         = nodetest.Crawled
	crawlRun        = nodetest.CrawlRun
	date            = nodetest.Date
	defect          = nodetest.Defect
	derived         = nodetest.Derived
	differs         = nodetest.Differs
	digest          = nodetest.Digest
	dumped          = admitted.Dumped
	epoch           = nodetest.Epoch
	errorObject     = nodetest.ErrorObject
	failuresAt      = nodetest.FailuresAt
	fromWire        = nodetest.FromWire
	hardwareEdited  = nodetest.HardwareEdited
	head            = nodetest.Head
	isUnauthorized  = nodetest.IsUnauthorized
	lastRead        = nodetest.LastRead
	leaves          = nodetest.Leaves
	levelLater      = nodetest.LevelLater
	listedRows      = nodetest.ListedRows
	login           = nodetest.Login
	loginJSON       = nodetest.LoginJSON
	loginToken      = nodetest.LoginToken
	marksOf         = nodetest.MarksOf
	mismatch        = nodetest.Mismatch
	nodeAdmin       = nodetest.NodeAdmin
	nodeRules       = nodetest.NodeRules
	operated        = nodetest.Operated
	parked          = nodetest.Parked
	pinAt           = nodetest.PinAt
	pinJSON         = nodetest.PinJSON
	probeAnswers    = nodetest.ProbeAnswers
	queriedTable    = nodetest.QueriedTable
	raw             = nodetest.Raw
	readsWith       = nodetest.ReadsWith
	recordAt        = nodetest.RecordAt
	redfishDo       = nodetest.RedfishDo
	redfishRefusal  = nodetest.RedfishRefusal
	redumped        = nodetest.Redumped
	refusalKind     = nodetest.RefusalKind
	refusedAs       = nodetest.RefusedAs
	refusedWith     = nodetest.RefusedWith
	relayedBy       = nodetest.RelayedBy
	relaying        = nodetest.Relaying
	relayOf         = nodetest.RelayOf
	replayAccount   = nodetest.ReplayAccount
	requestsAt      = nodetest.RequestsAt
	requestsOf      = nodetest.RequestsOf
	resolved        = nodetest.Resolved
	resourceAt      = nodetest.ResourceAt
	restarted       = nodetest.Restarted
	rootDump        = admitted.RootDump
	scaleAct        = nodetest.ScaleAct
	scaleOf         = nodetest.ScaleOf
	scheduled       = nodetest.Scheduled
	scheduledAs     = nodetest.ScheduledAs
	scheduleOf      = nodetest.ScheduleOf
	sendRoot        = nodetest.SendRoot
	sent            = nodetest.Sent
	servedQueries   = nodetest.ServedQueries
	servingAgain    = nodetest.ServingAgain
	sessionCapture  = nodetest.SessionCapture
	slotOf          = nodetest.SlotOf
	snapshotOf      = nodetest.SnapshotOf
	socketDir       = testkit.SocketDir
	spliceMember    = nodetest.SpliceMember
	startedTLS      = nodetest.StartedTLS
	statusBlock     = nodetest.StatusBlock
	tried           = nodetest.Tried
	unmodelledOf    = nodetest.UnmodelledOf
	unswitched      = nodetest.Unswitched
	value           = nodetest.Value
	waiting         = nodetest.Waiting
	wantExpanded    = nodetest.WantExpanded
	wantHeld        = nodetest.WantHeld
	wantInlined     = nodetest.WantInlined
	wantRefused     = nodetest.WantRefused
	wantReset       = nodetest.WantReset
	wantSet         = nodetest.WantSet
	wantState       = nodetest.WantState
	wireClient      = nodetest.WireClient
	withRules       = nodetest.WithRules
)

const (
	pinnedReading = machines.PinnedReading
	qryCPUs       = machines.QryCPUs
	qryRelayed    = machines.QryRelayed
	qrySystem     = machines.QrySystem
	relaySet      = machines.RelaySet
)

var (
	qryAccel   = machines.QryAccel
	qryLinkSet = machines.QryLinkSet
)
