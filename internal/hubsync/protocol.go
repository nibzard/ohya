package hubsync

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/nibzard/ohya/internal/memory"
	"github.com/nibzard/ohya/internal/record"
	"github.com/nibzard/ohya/internal/workspace"
)

const ProtocolVersion = 1

const (
	maxDeviceIDLen = 64
	maxSourceIDLen = 64
	maxAgentLen    = 64
	maxPathLen     = 4096
	maxMessageLen  = 1024
	maxSecretLen   = 128

	MaxRecordBytes = record.DefaultMaxBytes

	MaxBatchBytes = 64 << 20

	MaxRecords = 65536

	MaxQueryBytes = memory.DefaultMaxQueryBytes

	MaxQueryResultBytes = 4 << 20

	MaxAnnotateRequestBytes = memory.DefaultMaxAnnotateRequestBytes

	MaxWorkspaces = 256

	MaxProbes = 4096

	maxRepoLen = workspace.MaxRepoBytes
)

const (
	markerRegistration    = 'R'
	markerBatch           = 'B'
	markerAck             = 'A'
	markerError           = 'E'
	markerHello           = 'H'
	markerPair            = 'P'
	markerCredential      = 'C'
	markerQuery           = 'Q'
	markerQueryResult     = 'S'
	markerAnnotate        = 'N'
	markerAnnotateRes     = 'K'
	markerWorkspaces      = 'W'
	markerPending         = 'D'
	markerCaps            = 'V'
	markerWelcome         = 'v'
	markerZBatch          = 'Z'
	markerDiagnostics     = 'G'
	markerDiagnosticsRes  = 'g'
	markerSourceWorkspace = 'F'
	markerProbes          = 'I'
	markerProbesReply     = 'i'
	markerInvitation      = 'J'
	markerInvitationReply = 'j'
)

type Capabilities uint16

const (
	CapZstdBatches     Capabilities = 1 << 0
	CapRemoteStatus    Capabilities = 1 << 1
	CapSourceWorkspace Capabilities = 1 << 2
	CapBatchProbes     Capabilities = 1 << 3
	CapRemoteInvites   Capabilities = 1 << 4
	CapReadOnlyCode    Capabilities = 1 << 5
)

var ErrTooLarge = errors.New("hubsync: frame exceeds its bounds")

var ErrVersion = errors.New("hubsync: unsupported protocol version")

var ErrAuthorizationFailed = errors.New("hubsync: the hub failed to authorize the device")

type ErrorCode uint8

const (
	CodeAuth ErrorCode = iota + 1
	CodeVersion
	CodeMalformed
	CodeTooLarge
	CodeRejected
	CodeOwnership
	CodeUnknownSource
	CodeUnsupported
	CodeBusy
	CodeInternal
	CodeNoRemote
	CodeDeadline
	CodeInvitePermission
	CodeInviteNotFound
	CodeQuotaExceeded
	CodeReadOnly
)

func (c ErrorCode) String() string {
	switch c {
	case CodeAuth:
		return "auth"
	case CodeVersion:
		return "version"
	case CodeMalformed:
		return "malformed"
	case CodeTooLarge:
		return "too-large"
	case CodeRejected:
		return "rejected"
	case CodeOwnership:
		return "ownership"
	case CodeUnknownSource:
		return "unknown-source"
	case CodeUnsupported:
		return "unsupported-agent"
	case CodeBusy:
		return "busy"
	case CodeInternal:
		return "internal"
	case CodeNoRemote:
		return "no-remote"
	case CodeDeadline:
		return "deadline"
	case CodeInvitePermission:
		return "invite-permission"
	case CodeInviteNotFound:
		return "invite-not-found"
	case CodeQuotaExceeded:
		return "quota-exceeded"
	case CodeReadOnly:
		return "read-only"
	default:
		return fmt.Sprintf("code(%d)", uint8(c))
	}
}

type Error struct {
	Code    ErrorCode
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("hubsync: %s: %s", e.Code, e.Message)
}

type Frame struct {
	Registration    *Registration
	Batch           *Batch
	Capabilities    *Capabilities
	Query           *Query
	Annotate        *Annotate
	Workspaces      *Workspaces
	Diagnostics     *DiagnosticsRequest
	SourceWorkspace *SourceWorkspace
	Probes          *Probes
	Invitation      *InvitationRequest
}

var errReadFrame = errors.New("hubsync: read frame")

type frameReader struct {
	r io.Reader
}

func (fr *frameReader) read(buf []byte) error {
	if _, err := io.ReadFull(fr.r, buf); err != nil {
		return fmt.Errorf("%w: %w", errReadFrame, err)
	}
	return nil
}

func (fr *frameReader) u8() (byte, error) {
	var b [1]byte
	if err := fr.read(b[:]); err != nil {
		return 0, err
	}
	return b[0], nil
}

func (fr *frameReader) u16() (uint16, error) {
	var b [2]byte
	if err := fr.read(b[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint16(b[:]), nil
}

func (fr *frameReader) u32() (uint32, error) {
	var b [4]byte
	if err := fr.read(b[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(b[:]), nil
}

func (fr *frameReader) i64() (int64, error) {
	var b [8]byte
	if err := fr.read(b[:]); err != nil {
		return 0, err
	}
	return int64(binary.BigEndian.Uint64(b[:])), nil
}

func (fr *frameReader) str16(max int, what string) (string, error) {
	s, err := fr.bytes16(max, what)
	if err != nil {
		return "", err
	}
	return nonEmpty(s, what)
}

func (fr *frameReader) str32(max int, what string) (string, error) {
	s, err := fr.bytes32(max, what)
	if err != nil {
		return "", err
	}
	return nonEmpty(s, what)
}

func nonEmpty(s []byte, what string) (string, error) {
	if len(s) == 0 {
		return "", fmt.Errorf("hubsync: frame has an empty %s", what)
	}
	return string(s), nil
}

func (fr *frameReader) bytes16(max int, what string) ([]byte, error) {
	n, err := fr.u16()
	if err != nil {
		return nil, err
	}
	return fr.bytes(uint32(n), max, what)
}

func (fr *frameReader) bytes32(max int, what string) ([]byte, error) {
	n, err := fr.u32()
	if err != nil {
		return nil, err
	}
	return fr.bytes(n, max, what)
}

const chunkedPayloadBytes = 64 << 10

func (fr *frameReader) bytes(n uint32, max int, what string) ([]byte, error) {
	if int64(n) > int64(max) {
		return nil, fmt.Errorf("%w: %s length %d exceeds %d", ErrTooLarge, what, n, max)
	}
	if n <= chunkedPayloadBytes {
		buf := make([]byte, int(n))
		if err := fr.read(buf); err != nil {
			return nil, err
		}
		return buf, nil
	}
	var chunk [chunkedPayloadBytes]byte
	buf := make([]byte, 0, chunkedPayloadBytes)
	for left := int64(n); left > 0; {
		size := min(left, chunkedPayloadBytes)
		if err := fr.read(chunk[:size]); err != nil {
			return nil, err
		}
		buf = append(buf, chunk[:size]...)
		left -= size
	}
	return buf, nil
}

func (fr *frameReader) head(what string) (byte, error) {
	marker, err := fr.u8()
	if err != nil {
		return 0, err
	}
	version, err := fr.u8()
	if err != nil {
		return 0, err
	}
	if version != ProtocolVersion {
		return 0, fmt.Errorf("%w: %s carries version %d, want %d", ErrVersion, what, version, ProtocolVersion)
	}
	return marker, nil
}

func ReadFrame(r io.Reader) (Frame, error) {
	fr := &frameReader{r: r}
	marker, err := fr.head("frame")
	if err != nil {
		return Frame{}, err
	}
	var f Frame
	switch marker {
	case markerRegistration:
		f.Registration, err = readRegistration(fr)
	case markerSourceWorkspace:
		f.SourceWorkspace, err = readSourceWorkspace(fr)
	case markerBatch:
		f.Batch, err = readBatch(fr)
	case markerZBatch:
		f.Batch, err = readZBatch(fr)
	case markerCaps:
		f.Capabilities, err = readCapabilities(fr)
	case markerQuery:
		f.Query, err = readQuery(fr)
	case markerAnnotate:
		f.Annotate, err = readAnnotate(fr)
	case markerWorkspaces:
		f.Workspaces, err = readWorkspaces(fr)
	case markerDiagnostics:
		f.Diagnostics, err = readDiagnosticsRequest(fr)
	case markerProbes:
		f.Probes, err = readProbes(fr)
	case markerInvitation:
		f.Invitation, err = readInvitationRequest(fr)
	default:
		err = fmt.Errorf("hubsync: bad frame marker %q", marker)
	}
	if err != nil {
		return Frame{}, err
	}
	return f, nil
}

func readReply[T any](r io.Reader, want byte, name string, read func(*frameReader) (T, error)) (T, *Error, error) {
	var none T
	fr := &frameReader{r: r}
	marker, err := fr.head("reply")
	if err != nil {
		return none, nil, err
	}
	switch marker {
	case want:
		reply, err := read(fr)
		if err != nil {
			return none, nil, err
		}
		return reply, nil, nil
	case markerError:
		refusal, err := readErrorFrame(fr)
		return none, refusal, err
	default:
		return none, nil, fmt.Errorf("hubsync: bad %s marker %q", name, marker)
	}
}

func readErrorFrame(fr *frameReader) (*Error, error) {
	code, err := fr.u8()
	if err != nil {
		return nil, err
	}
	msg, err := fr.bytes16(maxMessageLen, "error message")
	if err != nil {
		return nil, err
	}
	if code == 0 {
		return nil, fmt.Errorf("hubsync: error frame carries no code")
	}
	return &Error{Code: ErrorCode(code), Message: string(msg)}, nil
}

type boundedField struct {
	value string
	max   int
	what  string
}

func checkFields(frame string, fields []boundedField) error {
	for _, f := range fields {
		if f.value == "" {
			return fmt.Errorf("hubsync: %s has an empty %s", frame, f.what)
		}
		if len(f.value) > f.max {
			return fmt.Errorf("%w: %s length %d exceeds %d", ErrTooLarge, f.what, len(f.value), f.max)
		}
	}
	return nil
}

var errNoCapabilities = errors.New("hubsync: capability frame offers no capabilities")

func WriteCapabilities(w io.Writer, caps Capabilities) error {
	if caps == 0 {
		return errNoCapabilities
	}
	head := []byte{markerCaps, ProtocolVersion}
	head = binary.BigEndian.AppendUint16(head, uint16(caps))
	return writeFrame(w, "capabilities", head)
}

func WriteWelcome(w io.Writer, caps Capabilities) error {
	head := []byte{markerWelcome, ProtocolVersion}
	head = binary.BigEndian.AppendUint16(head, uint16(caps))
	return writeFrame(w, "welcome", head)
}

func ReadWelcome(r io.Reader) (Capabilities, *Error, error) {
	return readReply(r, markerWelcome, "welcome", func(fr *frameReader) (Capabilities, error) {
		caps, err := fr.u16()
		return Capabilities(caps), err
	})
}

func readCapabilities(fr *frameReader) (*Capabilities, error) {
	n, err := fr.u16()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, errNoCapabilities
	}
	caps := Capabilities(n)
	return &caps, nil
}

func WriteError(w io.Writer, code ErrorCode, msg string) error {
	head := []byte{markerError, ProtocolVersion, byte(code)}
	head = appendStr16(head, truncate(msg, maxMessageLen))
	return writeFrame(w, "error frame", head)
}

func writeFrame(w io.Writer, what string, frame []byte) error {
	if _, err := w.Write(frame); err != nil {
		return fmt.Errorf("hubsync: write %s: %w", what, err)
	}
	return nil
}

func writePayload(w io.Writer, marker byte, what string, payload []byte) error {
	return writeFrame(w, what, appendStr32([]byte{marker, ProtocolVersion}, payload))
}

func appendStr16(buf []byte, s string) []byte {
	buf = binary.BigEndian.AppendUint16(buf, uint16(len(s)))
	return append(buf, s...)
}

func appendStr32[S string | []byte](buf []byte, s S) []byte {
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(s)))
	return append(buf, s...)
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}
