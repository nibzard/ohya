package hubsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/nibzard/ohya/internal/observe"
)

const (
	DiagnosticsFormatVersion = 1

	MaxDiagnosticsResultBytes = 256 << 10

	DefaultMaxDiagnostics = 2

	DefaultDiagnosticsTimeout = 5 * time.Second

	DefaultDiagnosticsInterval = 10 * time.Second
)

var ErrRemoteStatusUnsupported = errors.New("hubsync: hub does not support remote status aggregates")

type DiagnosticsProvider interface {
	RemoteStatus(ctx context.Context) (RemoteStatus, error)
}

type DiagnosticsRequest struct {
	FormatVersion uint8
}

type RemoteIdentity struct {
	DeviceID             string         `json:"device_id,omitempty"`
	LocalIngestDeviceIDs []string       `json:"local_ingest_device_ids"`
	Version              string         `json:"version"`
	Revision             string         `json:"revision"`
	Dirty                string         `json:"dirty"`
	Go                   string         `json:"go"`
	OS                   string         `json:"os"`
	Arch                 string         `json:"arch"`
	Schema               int            `json:"schema"`
	Parsers              map[string]int `json:"parsers"`
}

type RemoteLimits struct {
	MaxConns       int   `json:"max_conns"`
	MaxBatchBytes  int64 `json:"max_batch_bytes"`
	MaxRecordBytes int64 `json:"max_record_bytes"`
	QueryTimeoutMS int64 `json:"query_timeout_ms"`
	QueryMaxRows   int   `json:"query_max_rows"`
	QueryMaxBytes  int   `json:"query_max_bytes"`
	QuotaBytes     int64 `json:"quota_bytes,omitempty"`
}

type RemoteStatus struct {
	FormatVersion         int                        `json:"format_version"`
	HubID                 string                     `json:"hub_id,omitempty"`
	Generation            uint64                     `json:"generation,omitempty"`
	ReadOnly              bool                       `json:"read_only,omitempty"`
	Hub                   RemoteIdentity             `json:"hub"`
	GeneratedWallMS       int64                      `json:"generated_wall_ms"`
	UptimeMS              *int64                     `json:"uptime_ms,omitempty"`
	SampledWallMS         *int64                     `json:"sampled_wall_ms,omitempty"`
	Roles                 []string                   `json:"roles,omitempty"`
	StorageFiles          map[string]int64           `json:"storage_files,omitempty"`
	StorageObservedWallMS int64                      `json:"storage_observed_wall_ms,omitempty"`
	Resources             map[string]observe.Reading `json:"resources,omitempty"`
	Limits                RemoteLimits               `json:"limits"`
}

func WriteDiagnosticsRequest(w io.Writer, formatVersion uint8) error {
	if formatVersion == 0 {
		formatVersion = DiagnosticsFormatVersion
	}
	return writeFrame(w, "diagnostics request", []byte{markerDiagnostics, ProtocolVersion, formatVersion})
}

func WriteDiagnosticsReply(w io.Writer, status RemoteStatus) error {
	payload, err := json.Marshal(status)
	if err != nil {
		return fmt.Errorf("hubsync: encode diagnostics status: %w", err)
	}
	if len(payload) > MaxDiagnosticsResultBytes {
		return fmt.Errorf("%w: diagnostics reply is %d bytes, want at most %d",
			ErrTooLarge, len(payload), MaxDiagnosticsResultBytes)
	}
	return writePayload(w, markerDiagnosticsRes, "diagnostics reply", payload)
}

func ReadDiagnosticsReply(r io.Reader) (RemoteStatus, *Error, error) {
	return readReply(r, markerDiagnosticsRes, "diagnostics reply", readRemoteStatus)
}

func readRemoteStatus(fr *frameReader) (RemoteStatus, error) {
	payload, err := fr.bytes32(MaxDiagnosticsResultBytes, "diagnostics result")
	if err != nil {
		return RemoteStatus{}, err
	}
	var status RemoteStatus
	if err := json.Unmarshal(payload, &status); err != nil {
		return RemoteStatus{}, fmt.Errorf("hubsync: decode diagnostics result: %w", err)
	}
	return status, nil
}

func readDiagnosticsRequest(fr *frameReader) (*DiagnosticsRequest, error) {
	v, err := fr.u8()
	if err != nil {
		return nil, err
	}
	return &DiagnosticsRequest{FormatVersion: v}, nil
}
