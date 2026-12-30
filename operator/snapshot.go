// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/danielgtaylor/huma/v2"
)

// takeBody gives the snapshot to be taken the name that it is fetched by.
type takeBody struct {
	Name string `json:"name" minLength:"1" maxLength:"64"`
}

// keeper holds the last snapshot that the node was told to take, or why it could not, until it is told to take another. It
// belongs to the node's API, not to its state: no snapshot holds it, and a restore, a move to another level and a restart
// after a crash leave it as it is.
type keeper struct {
	mu   sync.Mutex // held while one is taken, so that of several the last taken is the one kept
	last atomic.Pointer[kept]
}

type kept struct {
	name  string
	state []byte
	err   error
}

// take keeps what snapshot gives, or why it gives none, as name.
func (k *keeper) take(name string, snapshot func() ([]byte, error)) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	next := &kept{name: name, err: ErrUnavailable} // as a panic leaves it
	defer func() { k.last.Store(next) }()
	next.state, next.err = snapshot()
	return next.err
}

// fetch is the snapshot kept as name, or the error it was refused with. It waits for none being taken.
func (k *keeper) fetch(name string) ([]byte, error) {
	last := k.last.Load()
	if last == nil || last.name != name {
		return nil, Conflict("not-taken")
	}
	return last.state, last.err
}

func (bl *builder) snapshots() {
	if bl.b.Snapshot != nil {
		k := &keeper{}
		add(bl, snapshotRead("snapshot", http.StatusConflict), 0,
			func(context.Context, *struct{}) (*huma.StreamResponse, error) { return streamed(bl.b.Snapshot()) })
		add(bl, post("snapshot/take"), maxActBytes, func(_ context.Context, in *named[takeBody]) (*ack, error) {
			return nil, k.take(in.Body.Name, bl.b.Snapshot)
		})
		add(bl, snapshotRead("snapshot/taken", http.StatusBadRequest, http.StatusConflict), 0,
			func(_ context.Context, in *struct {
				Name string `query:"name" required:"true" minLength:"1" maxLength:"64"`
			}) (*huma.StreamResponse, error) {
				return streamed(k.fetch(in.Name))
			})
	}
	if bl.b.Restore != nil {
		if bl.b.RestoreBytes <= 0 {
			panic("operator: Backend.RestoreBytes is not positive")
		}
		turn := new(sync.Mutex) // the two hold one body between them
		takesSnapshot(bl, "restore", turn, bl.b.Restore)
		if bl.b.RestoreCheck != nil {
			takesSnapshot(bl, "restore/check", turn, bl.b.RestoreCheck)
		}
	}
}

// takesSnapshot registers the call at path that hands a snapshot to take, each body read and held in turn.
func takesSnapshot(bl *builder, path string, turn *sync.Mutex, take func([]byte) error) {
	op := post(path)
	op.SkipValidateBody = true
	op.RequestBody = &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{
		"application/json": {Schema: &huma.Schema{}}}}
	op.Metadata = map[string]any{inTurn: turn}
	add(bl, op, int64(bl.b.RestoreBytes), func(_ context.Context, in *struct{ RawBody []byte }) (*ack, error) {
		return nil, take(in.RawBody)
	})
}

// snapshotRead is the read of a snapshot at path, which may be refused with refusals.
func snapshotRead(path string, refusals ...int) huma.Operation {
	op := get(path)
	op.Metadata = map[string]any{"refusals": refusals}
	op.Responses = map[string]*huma.Response{"200": {Description: "The node's snapshot",
		Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{}}}}}
	return op
}

// streamed answers with the snapshot s, which it does not copy.
func streamed(s []byte, err error) (*huma.StreamResponse, error) {
	if err != nil {
		return nil, err
	}
	return &huma.StreamResponse{Body: func(ctx huma.Context) {
		ctx.SetHeader("Content-Type", "application/json")
		_, _ = ctx.BodyWriter().Write(s)
		_, _ = ctx.BodyWriter().Write([]byte{'\n'})
	}}, nil
}
