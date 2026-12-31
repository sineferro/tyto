// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"maps"
	"slices"
	"time"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
)

// The most an event service may say a failed push is tried again, and waited for between tries.
const (
	maxRetries       = 10
	maxRetryInterval = time.Hour
)

// LogError is a log that a set names and its capture cannot grow: the log, by its name, and what is missing.
type LogError struct{ Log, Why string }

func (e *LogError) Error() string {
	return "/capabilities/event-log/logs/" + e.Log + "/service: " + e.Why
}

func (e *LogError) Unwrap() error { return ErrConfig }

// buildEvents takes the logs the event log models, each at the LogService the capture holds with its entries, and
// the event service that sends what they append, which needs them: the one the service root links, or the one it
// names. A trigger names a key the machine could hold, or a pattern that the platform held to its hardware.
func buildEvents(s *Set, b *building, caps platform.Capabilities) error {
	l, svc := caps.EventLog, caps.EventService
	if l == nil {
		return ErrConfig
	}
	for _, name := range slices.Sorted(maps.Keys(l.Logs)) {
		m := l.Logs[name]
		at, err := b.resolved(m.Service)
		if err != nil {
			return err
		}
		// Two forms may name one service; only the first log at it would be served, while both appended.
		if slices.ContainsFunc(s.logs, func(e controller.EventLog) bool { return e.Service == at }) {
			return ErrConfig
		}
		var service struct{ Entries ref }
		if !body(b.ctx.Source, at, &service) {
			return &LogError{name, "the capture does not hold the log service"}
		}
		if service.Entries.ID == "" {
			return &LogError{name, "the captured log service links no Entries"}
		}
		if res, ok := b.ctx.Source.Captured(service.Entries.ID); !ok || res.Status/100 != 2 || !jsondoc.IsObject(res.Body) {
			return &LogError{name, "the capture does not hold the Entries of the log service"}
		}
		m.Entries = maps.Clone(m.Entries)
		for id, e := range m.Entries {
			if e.Origin, err = b.resolved(e.Origin); err != nil {
				return err
			}
			m.Entries[id] = e
		}
		s.logs = append(s.logs, controller.EventLog{Name: name, Service: at, Entries: service.Entries.ID, Model: m})
	}
	if svc == nil {
		return nil
	}
	var root struct{ EventService ref }
	at, err := b.resolved(svc.Service)
	if err != nil {
		return err
	}
	if at == "" {
		if !body(b.ctx.Source, "/redfish/v1", &root) {
			return ErrConfig
		}
		at = root.EventService.ID
	}
	var es struct {
		Subscriptions ref
		Stream        string `json:"ServerSentEventUri"`
		Retries       *int   `json:"DeliveryRetryAttempts"`
		Interval      *int   `json:"DeliveryRetryIntervalSeconds"`
	}
	if !body(b.ctx.Source, at, &es) || es.Subscriptions.ID == "" || es.Retries == nil || es.Interval == nil ||
		*es.Retries < 0 || *es.Retries > maxRetries || *es.Interval < 1 ||
		time.Duration(*es.Interval)*time.Second > maxRetryInterval {
		return ErrConfig
	}
	s.events = &controller.Events{Subscriptions: es.Subscriptions.ID, Stream: es.Stream,
		Retries: *es.Retries, Interval: time.Duration(*es.Interval) * time.Second, EventService: *svc}
	return nil
}
