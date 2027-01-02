// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"log/slog"

	"github.com/danielgtaylor/huma/v2"
	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/updraft/edgeapi/edgeserver"
)

// EdgeServer serves the edge calls, by which a plant gives a node's machine its air, coolant and power. It is here as the
// framework of the calls is linked by this package alone. A nil device is a machine that has no edge.
func EdgeServer(device edgeserver.Device, c clock.Clock, log *slog.Logger) *edgeserver.Server {
	return edgeserver.New(edgeserver.Config{Device: device, Clock: c, Log: log, Token: "The operator's token of the node.",
		Info: huma.Info{Title: "tyto edge API", Version: "v0", Description: "What a plant and a node's machine tell each other.",
			License: &huma.License{Name: "BSD-3-Clause", Identifier: "BSD-3-Clause"}}})
}
