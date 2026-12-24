// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
)

// The helpers the tests of node and of its composition share, under the names the tests use.
type (
	bundleStep = nodetest.BundleStep

	served = nodetest.Served
)

const (
	farID               = nodetest.FarID
	farPath             = nodetest.FarPath
	heldState           = nodetest.HeldState
	levelsHost          = nodetest.LevelsSystem
	levelsImage         = nodetest.LevelsImage
	levelsL1            = nodetest.LevelsL1
	levelsL2            = nodetest.LevelsL2
	levelsReset         = nodetest.LevelsReset
	nearID              = nodetest.NearID
	nearPath            = nodetest.NearPath
	plainLife           = nodetest.PlainLife
	plantedSystemSerial = nodetest.PlantedSystemSerial
	plantedUUID         = nodetest.PlantedUUID
	sessionFamily       = nodetest.SessionFamily
	surfaceWait         = nodetest.SurfaceWait

	levelsOne = nodetest.LevelsOne
	levelsTwo = nodetest.LevelsTwo

	systemsAt = nodetest.SystemsAt
)

var (
	accounted      = nodetest.Accounted
	adminSend      = nodetest.AdminSend
	adminWant      = nodetest.AdminWant
	advancedBy     = nodetest.AdvancedBy
	advanceLater   = nodetest.AdvanceLater
	answered       = nodetest.Answered
	answeredBy     = nodetest.AnsweredBy
	answerOrClose  = nodetest.AnswerOrClose
	failuresAt     = nodetest.FailuresAt
	hardwareEdited = nodetest.HardwareEdited
	levelLater     = nodetest.LevelLater
	listedRows     = nodetest.ListedRows
	loginToken     = nodetest.LoginToken
	operated       = nodetest.Operated
	parked         = nodetest.Parked
	restarted      = nodetest.Restarted
	scaleAct       = nodetest.ScaleAct
	scaleOf        = nodetest.ScaleOf
	scheduled      = nodetest.Scheduled
	scheduledAs    = nodetest.ScheduledAs
	scheduleOf     = nodetest.ScheduleOf
	servingAgain   = nodetest.ServingAgain
	slotOf         = nodetest.SlotOf
	snapshotOf     = nodetest.SnapshotOf
	startedTLS     = nodetest.StartedTLS
	tried          = nodetest.Tried
	unmodelledOf   = nodetest.UnmodelledOf
	waiting        = nodetest.Waiting
	wantHeld       = nodetest.WantHeld
	wantRefused    = nodetest.WantRefused
	wantReset      = nodetest.WantReset
	wantSet        = nodetest.WantSet
	wantState      = nodetest.WantState

	asCaptured = nodetest.AsCaptured

	date    = nodetest.Date
	defect  = nodetest.Defect
	derived = nodetest.Derived

	login     = nodetest.Login
	marksOf   = nodetest.MarksOf
	nodeAdmin = nodetest.NodeAdmin

	pinJSON      = nodetest.PinJSON
	probeAnswers = nodetest.ProbeAnswers
	queriedTable = nodetest.QueriedTable

	readsWith = nodetest.ReadsWith
	recordAt  = nodetest.RecordAt

	redfishRefusal = nodetest.RedfishRefusal
	redumped       = nodetest.Redumped
	refusalKind    = nodetest.RefusalKind
	refusedAs      = nodetest.RefusedAs
	refusedWith    = nodetest.RefusedWith
	relayedBy      = nodetest.RelayedBy
	relayOf        = nodetest.RelayOf

	resolved       = nodetest.Resolved
	resourceAt     = nodetest.ResourceAt
	servedQueries  = nodetest.ServedQueries
	sessionCapture = nodetest.SessionCapture
	socketDir      = testkit.SocketDir
	spliceMember   = nodetest.SpliceMember

	wantExpanded = nodetest.WantExpanded
	wantInlined  = nodetest.WantInlined
	wireClient   = nodetest.WireClient
	withRules    = nodetest.WithRules
)

func manual[T any](v T) profile.Value[T] { return nodetest.Manual(v) }

const (
	qryCPUs    = machines.QryCPUs
	qryRelayed = machines.QryRelayed
	qrySystem  = machines.QrySystem
	relaySet   = machines.RelaySet
)

var (
	qryAccel   = machines.QryAccel
	qryLinkSet = machines.QryLinkSet
)
