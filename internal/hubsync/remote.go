package hubsync

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"

	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/store"
)

type Query struct {
	SQL string
}

type Annotate struct {
	Request []byte
}

func readQuery(fr *frameReader) (*Query, error) {
	sql, err := fr.bytes32(MaxQueryBytes, "query")
	if err != nil {
		return nil, err
	}
	if len(sql) == 0 {
		return nil, fmt.Errorf("hubsync: query frame has no SQL text")
	}
	return &Query{SQL: string(sql)}, nil
}

func readAnnotate(fr *frameReader) (*Annotate, error) {
	request, err := fr.bytes32(MaxAnnotateRequestBytes, "annotate request")
	if err != nil {
		return nil, err
	}
	if len(request) == 0 {
		return nil, fmt.Errorf("hubsync: annotate frame has no request JSON")
	}
	return &Annotate{Request: request}, nil
}

func ReadQueryReply(r io.Reader) (memory.Result, *Error, error) {
	return readReply(r, markerQueryResult, "query reply", readQueryResult)
}

func readQueryResult(fr *frameReader) (memory.Result, error) {
	payload, err := fr.bytes32(MaxQueryResultBytes, "query result")
	if err != nil {
		return memory.Result{}, err
	}
	var result memory.Result
	if err := json.Unmarshal(payload, &result); err != nil {
		return memory.Result{}, fmt.Errorf("hubsync: decode query result: %w", err)
	}
	return result, nil
}

func ReadAnnotateReply(r io.Reader) (store.AnnotateResult, *Error, error) {
	return readReply(r, markerAnnotateRes, "annotate reply", readAnnotateResult)
}

func readAnnotateResult(fr *frameReader) (store.AnnotateResult, error) {
	applied, err := fr.i64()
	if err != nil {
		return store.AnnotateResult{}, err
	}
	unchanged, err := fr.i64()
	if err != nil {
		return store.AnnotateResult{}, err
	}
	if applied < 0 || unchanged < 0 || applied > 1<<31 || unchanged > 1<<31 {
		return store.AnnotateResult{}, fmt.Errorf(
			"hubsync: annotate result counts %d, %d are out of range", applied, unchanged)
	}
	return store.AnnotateResult{Applied: int(applied), Unchanged: int(unchanged)}, nil
}

func checkQuery(sql string) error {
	if len(sql) > MaxQueryBytes {
		return fmt.Errorf("%w: %w: query holds %d bytes, want at most %d",
			ErrTooLarge, memory.ErrQueryTooLarge, len(sql), MaxQueryBytes)
	}
	if err := memory.CheckStatement(sql); err != nil {
		return fmt.Errorf("hubsync: %w", err)
	}
	return nil
}

func WriteQuery(w io.Writer, sql string) error {
	if err := checkQuery(sql); err != nil {
		return err
	}
	return transportError(writePayload(w, markerQuery, "query", []byte(sql)))
}

func checkAnnotate(request []byte) error {
	if len(request) == 0 {
		return fmt.Errorf("%w: hubsync: annotate request has no JSON", memory.ErrAnnotateRejected)
	}
	if len(request) > MaxAnnotateRequestBytes {
		return fmt.Errorf("%w: annotate request holds %d bytes, want at most %d",
			ErrTooLarge, len(request), MaxAnnotateRequestBytes)
	}
	return nil
}

func WriteAnnotate(w io.Writer, request []byte) error {
	if err := checkAnnotate(request); err != nil {
		return err
	}
	return transportError(writePayload(w, markerAnnotate, "annotate request", request))
}

func WriteQueryResult(w io.Writer, r memory.Result) error {
	payload, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("hubsync: encode query result: %w", err)
	}
	if len(payload) > MaxQueryResultBytes {
		return fmt.Errorf("%w: query result holds %d bytes, want at most %d; lower the engine's output limit",
			ErrTooLarge, len(payload), MaxQueryResultBytes)
	}
	return writePayload(w, markerQueryResult, "query result", payload)
}

func WriteAnnotateResult(w io.Writer, r store.AnnotateResult) error {
	head := []byte{markerAnnotateRes, ProtocolVersion}
	head = binary.BigEndian.AppendUint64(head, uint64(r.Applied))
	head = binary.BigEndian.AppendUint64(head, uint64(r.Unchanged))
	return writeFrame(w, "annotate result", head)
}
