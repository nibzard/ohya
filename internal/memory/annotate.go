package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/nibzard/ohya/internal/observe"
	"github.com/nibzard/ohya/internal/store"
)

var ErrAnnotateRejected = errors.New("annotate tool")

type annotateRequestJSON struct {
	Operations []json.RawMessage `json:"operations"`
}

type annotateOperationJSON struct {
	Op        *string         `json:"op"`
	EventID   *int64          `json:"event_id"`
	Namespace *string         `json:"namespace"`
	Key       *string         `json:"key"`
	Value     json.RawMessage `json:"value,omitempty"`
}

func (e *Engine) Annotate(ctx context.Context, raw json.RawMessage) (store.AnnotateResult, error) {
	return e.AnnotateAs(ctx, e.options.WriterID, raw)
}

func (e *Engine) AnnotateAs(ctx context.Context, writerID string, raw json.RawMessage) (store.AnnotateResult, error) {
	if !e.traced {
		return e.annotateAs(ctx, writerID, raw, &observe.AnnotateOps{})
	}
	origin := OriginFromContext(ctx)
	if origin.Path == "" {
		origin.Path = observe.UsagePathLocal
	}
	if origin.DeviceID == "" && origin.Path == observe.UsagePathLocal {
		origin.DeviceID = writerID
	}
	trace := newQueryTrace()
	ops := &observe.AnnotateOps{}
	start := time.Now()
	result, err := e.annotateAs(ctx, writerID, raw, ops)
	trace.mu.Lock()
	trace.phases.TotalMS = elapsedMS(time.Since(start))
	trace.mu.Unlock()
	trace.finish()
	if e.options.Usage != nil {
		e.options.Usage.Record(trace.usageRecord(e, origin, Result{}, err, ops))
	}
	e.reportAnnotate(result, err)
	return result, err
}

func (e *Engine) annotateAs(ctx context.Context, writerID string, raw json.RawMessage, ops *observe.AnnotateOps) (store.AnnotateResult, error) {
	if len(raw) == 0 {
		return store.AnnotateResult{}, fmt.Errorf("%w: missing arguments", ErrAnnotateRejected)
	}
	if len(raw) > e.options.MaxAnnotateRequestBytes {
		return store.AnnotateResult{}, fmt.Errorf("%w: request holds %d bytes, above the %d byte limit",
			ErrAnnotateRejected, len(raw), e.options.MaxAnnotateRequestBytes)
	}
	if e.writer == nil {
		return store.AnnotateResult{}, fmt.Errorf("%w: no hub writer configured", ErrAnnotateRejected)
	}
	var request annotateRequestJSON
	if err := decodeStrict(raw, &request); err != nil {
		return store.AnnotateResult{}, fmt.Errorf("%w: arguments: %w", ErrAnnotateRejected, err)
	}
	if request.Operations == nil {
		return store.AnnotateResult{}, fmt.Errorf("%w: arguments: missing operations", ErrAnnotateRejected)
	}
	if len(request.Operations) > store.MaxAnnotationOperations {
		return store.AnnotateResult{}, fmt.Errorf("%w: %d operations exceed the limit of %d",
			ErrAnnotateRejected, len(request.Operations), store.MaxAnnotationOperations)
	}
	operations := make([]store.AnnotationOp, 0, len(request.Operations))
	for i, rawOp := range request.Operations {
		op, err := e.decodeOperation(i, rawOp)
		if err != nil {
			return store.AnnotateResult{}, err
		}
		switch op.Op {
		case store.AnnotationUpsert:
			ops.Upsert++
		case store.AnnotationDelete:
			ops.Delete++
		}
		operations = append(operations, op)
	}
	select {
	case e.slots <- struct{}{}:
		defer func() { <-e.slots }()
	default:
		return store.AnnotateResult{}, ErrBusy
	}
	runCtx, cancel := context.WithTimeout(ctx, e.options.Deadline)
	defer cancel()
	storeStart := time.Now()
	result, err := store.Annotate(runCtx, e.writer, writerID, operations)
	e.observer.Observe("annotate_duration", time.Since(storeStart))
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return store.AnnotateResult{}, fmt.Errorf("%w (%s per call): %w", ErrDeadline, e.options.Deadline, err)
	}
	return result, err
}

func (e *Engine) decodeOperation(index int, raw json.RawMessage) (store.AnnotationOp, error) {
	var op annotateOperationJSON
	if err := decodeStrict(raw, &op); err != nil {
		return store.AnnotationOp{}, fmt.Errorf("%w: operation %d: %w", ErrAnnotateRejected, index, err)
	}
	missing := func(field string) error {
		return fmt.Errorf("%w: operation %d: missing %s", ErrAnnotateRejected, index, field)
	}
	switch {
	case op.Op == nil:
		return store.AnnotationOp{}, missing("op")
	case op.EventID == nil:
		return store.AnnotationOp{}, missing("event_id")
	case op.Namespace == nil:
		return store.AnnotationOp{}, missing("namespace")
	case op.Key == nil:
		return store.AnnotationOp{}, missing("key")
	}
	result := store.AnnotationOp{
		Op:        store.AnnotationOpKind(*op.Op),
		EventID:   *op.EventID,
		Namespace: *op.Namespace,
		Key:       *op.Key,
	}
	switch result.Op {
	case store.AnnotationUpsert:
		if op.Value == nil {
			return store.AnnotationOp{}, fmt.Errorf("%w: operation %d: upsert requires a JSON value", ErrAnnotateRejected, index)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, op.Value); err != nil {
			return store.AnnotationOp{}, fmt.Errorf("%w: operation %d: value is not valid JSON: %w", ErrAnnotateRejected, index, err)
		}
		result.Value = compact.String()
	case store.AnnotationDelete:
		if op.Value != nil {
			return store.AnnotationOp{}, fmt.Errorf("%w: operation %d: delete takes no value; omit it", ErrAnnotateRejected, index)
		}
	default:
		return store.AnnotationOp{}, fmt.Errorf("%w: operation %d: unknown op %q, want %q or %q",
			ErrAnnotateRejected, index, *op.Op, store.AnnotationUpsert, store.AnnotationDelete)
	}
	return result, nil
}

func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("input holds trailing content after JSON value")
	}
	return nil
}
