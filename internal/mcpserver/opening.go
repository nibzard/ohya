package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nibzard/ohya/internal/store"
)

var (
	ErrOpening    = errors.New("the hub database is still opening: another process holds its write lock, for example for a migration, which can take minutes on a large hub; try again later")
	ErrClosed     = errors.New("mcpserver: backend is closed")
	errNilBackend = errors.New("mcpserver: backend is unavailable")
)

type openingPhase uint8

const (
	openingPending openingPhase = iota
	openingReady
	openingFailed
	openingClosed
)

type Opening struct {
	deadline  time.Duration
	done      chan struct{}
	cancel    context.CancelFunc
	closeOnce sync.Once

	mu      sync.Mutex
	phase   openingPhase
	backend Backend
	closeFn func()
	err     error
}

func OpenInBackground(ctx context.Context, o EngineOptions, open func(context.Context) (Backend, func(), error)) *Opening {
	ctx, cancel := context.WithCancel(ctx)
	o = o.withDefaults()
	opening := &Opening{
		deadline: o.Deadline,
		done:     make(chan struct{}),
		cancel:   cancel,
		phase:    openingPending,
	}
	go func() {
		backend, closeFn, err := open(ctx)
		opening.finishOpen(backend, closeFn, err)
	}()
	return opening
}

func (o *Opening) finishOpen(backend Backend, closeFn func(), err error) {
	defer close(o.done)

	o.mu.Lock()
	o.err = err
	if o.phase == openingClosed {
		o.closeFn = closeFn
		o.mu.Unlock()
		o.closeBackend()
		return
	}
	if err != nil {
		o.phase = openingFailed
		o.closeFn = closeFn
		o.mu.Unlock()
		o.closeBackend()
		return
	}
	o.backend = backend
	o.closeFn = closeFn
	o.phase = openingReady
	o.mu.Unlock()
}

func (o *Opening) closeBackend() {
	o.closeOnce.Do(func() {
		o.mu.Lock()
		closeFn := o.closeFn
		o.closeFn = nil
		o.mu.Unlock()
		if closeFn != nil {
			closeFn()
		}
	})
}

func (o *Opening) state() (Backend, bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch o.phase {
	case openingPending:
		return nil, false, nil
	case openingReady:
		if o.backend == nil {
			return nil, true, errNilBackend
		}
		return o.backend, true, nil
	case openingFailed:
		return nil, true, o.err
	case openingClosed:
		return nil, true, ErrClosed
	default:
		return nil, true, ErrClosed
	}
}

func (o *Opening) ready(ctx context.Context) (Backend, error) {
	if backend, done, err := o.state(); done {
		return backend, err
	}
	timer := time.NewTimer(o.deadline)
	defer timer.Stop()
	select {
	case <-o.done:
		backend, _, err := o.state()
		return backend, err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		if backend, done, err := o.state(); done {
			return backend, err
		}
		return nil, ErrOpening
	}
}

func (o *Opening) Query(ctx context.Context, query string) (Result, error) {
	backend, err := o.ready(ctx)
	if err != nil {
		return Result{}, err
	}
	return backend.Query(ctx, query)
}

func (o *Opening) AnnotateAs(ctx context.Context, writerID string, raw json.RawMessage) (store.AnnotateResult, error) {
	backend, err := o.ready(ctx)
	if err != nil {
		return store.AnnotateResult{}, err
	}
	return backend.AnnotateAs(ctx, writerID, raw)
}

func (o *Opening) Wait() error {
	<-o.done
	o.mu.Lock()
	err := o.err
	o.mu.Unlock()
	return err
}

func (o *Opening) Close() error {
	o.mu.Lock()
	alreadyClosed := o.phase == openingClosed
	o.phase = openingClosed
	o.mu.Unlock()

	if !alreadyClosed {
		o.cancel()
	}
	<-o.done
	o.closeBackend()

	o.mu.Lock()
	err := o.err
	o.mu.Unlock()
	return err
}
