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
	n, err := fr.u32()
	if err != nil {
		return nil, err
	}
	sql, err := fr.bytes(n, MaxQueryBytes, "query")
	if err != nil {
		return nil, err
	}
	if len(sql) == 0 {
		return nil, fmt.Errorf("hubsync: query frame has no SQL text")
	}
	return &Query{SQL: string(sql)}, nil
}

func readAnnotate(fr *frameReader) (*Annotate, error) {
	n, err := fr.u32()
	if err != nil {
		return nil, err
	}
	request, err := fr.bytes(n, MaxAnnotateRequestBytes, "annotate request")
	if err != nil {
		return nil, err
	}
	if len(request) == 0 {
		return nil, fmt.Errorf("hubsync: annotate frame has no request JSON")
	}
	return &Annotate{Request: request}, nil
}

func ReadQueryReply(r io.Reader) (memory.Result, *Error, error) {
	fr := &frameReader{r: r}
	marker, err := replyHead(fr)
	if err != nil {
		return memory.Result{}, nil, err
	}
	switch marker {
	case markerQueryResult:
		n, err := fr.u32()
		if err != nil {
			return memory.Result{}, nil, err
		}
		payload, err := fr.bytes(n, MaxQueryResultBytes, "query result")
		if err != nil {
			return memory.Result{}, nil, err
		}
		var result memory.Result
		if err := json.Unmarshal(payload, &result); err != nil {
			return memory.Result{}, nil, fmt.Errorf("hubsync: decode query result: %w", err)
		}
		return result, nil, nil
	case markerError:
		perr, err := readErrorFrame(fr)
		if err != nil {
			return memory.Result{}, nil, err
		}
		return memory.Result{}, perr, nil
	default:
		return memory.Result{}, nil, fmt.Errorf("hubsync: bad query reply marker %q", marker)
	}
}

func ReadAnnotateReply(r io.Reader) (store.AnnotateResult, *Error, error) {
	fr := &frameReader{r: r}
	marker, err := replyHead(fr)
	if err != nil {
		return store.AnnotateResult{}, nil, err
	}
	switch marker {
	case markerAnnotateRes:
		var r store.AnnotateResult
		applied, err := fr.i64()
		if err != nil {
			return store.AnnotateResult{}, nil, err
		}
		unchanged, err := fr.i64()
		if err != nil {
			return store.AnnotateResult{}, nil, err
		}
		if applied < 0 || unchanged < 0 || applied > 1<<31 || unchanged > 1<<31 {
			return store.AnnotateResult{}, nil, fmt.Errorf(
				"hubsync: annotate result counts %d, %d are out of range", applied, unchanged)
		}
		r.Applied, r.Unchanged = int(applied), int(unchanged)
		return r, nil, nil
	case markerError:
		perr, err := readErrorFrame(fr)
		if err != nil {
			return store.AnnotateResult{}, nil, err
		}
		return store.AnnotateResult{}, perr, nil
	default:
		return store.AnnotateResult{}, nil, fmt.Errorf("hubsync: bad annotate reply marker %q", marker)
	}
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
	if err := writePayload(w, markerQuery, []byte(sql)); err != nil {
		return fmt.Errorf("%w: hubsync: write query: %w", ErrTransport, err)
	}
	return nil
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
	if err := writePayload(w, markerAnnotate, []byte(request)); err != nil {
		return fmt.Errorf("%w: hubsync: write annotate request: %w", ErrTransport, err)
	}
	return nil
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
	if err := writePayload(w, markerQueryResult, []byte(payload)); err != nil {
		return fmt.Errorf("hubsync: write query result: %w", err)
	}
	return nil
}

func WriteAnnotateResult(w io.Writer, r store.AnnotateResult) error {
	head := []byte{markerAnnotateRes, ProtocolVersion}
	var wide [8]byte
	binary.BigEndian.PutUint64(wide[:], uint64(r.Applied))
	head = append(head, wide[:]...)
	binary.BigEndian.PutUint64(wide[:], uint64(r.Unchanged))
	head = append(head, wide[:]...)
	if _, err := w.Write(head); err != nil {
		return fmt.Errorf("hubsync: write annotate result: %w", err)
	}
	return nil
}
