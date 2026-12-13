package hubsync

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/nibzard/ohya/internal/claudecode"
	"github.com/nibzard/ohya/internal/memory"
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

	MaxRecordBytes = claudecode.DefaultMaxRecordBytes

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
	n, err := fr.u16()
	if err != nil {
		return "", err
	}
	s, err := fr.bytes(uint32(n), max, what)
	if err != nil {
		return "", err
	}
	if len(s) == 0 {
		return "", fmt.Errorf("hubsync: frame has an empty %s", what)
	}
	return string(s), nil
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

func ReadFrame(r io.Reader) (Frame, error) {
	fr := &frameReader{r: r}
	marker, err := fr.u8()
	if err != nil {
		return Frame{}, err
	}
	version, err := fr.u8()
	if err != nil {
		return Frame{}, err
	}
	if version != ProtocolVersion {
		return Frame{}, fmt.Errorf("%w: frame carries version %d, want %d",
			ErrVersion, version, ProtocolVersion)
	}
	switch marker {
	case markerRegistration:
		reg, err := readRegistration(fr)
		if err != nil {
			return Frame{}, err
		}
		return Frame{Registration: reg}, nil
	case markerSourceWorkspace:
		sw, err := readSourceWorkspace(fr)
		if err != nil {
			return Frame{}, err
		}
		return Frame{SourceWorkspace: sw}, nil
	case markerBatch:
		b, err := readBatch(fr)
		if err != nil {
			return Frame{}, err
		}
		return Frame{Batch: b}, nil
	case markerZBatch:
		b, err := readZBatch(fr)
		if err != nil {
			return Frame{}, err
		}
		return Frame{Batch: b}, nil
	case markerCaps:
		caps, err := fr.u16()
		if err != nil {
			return Frame{}, err
		}
		if caps == 0 {
			return Frame{}, fmt.Errorf("hubsync: capability frame offers no capabilities")
		}
		c := Capabilities(caps)
		return Frame{Capabilities: &c}, nil
	case markerQuery:
		q, err := readQuery(fr)
		if err != nil {
			return Frame{}, err
		}
		return Frame{Query: q}, nil
	case markerAnnotate:
		a, err := readAnnotate(fr)
		if err != nil {
			return Frame{}, err
		}
		return Frame{Annotate: a}, nil
	case markerWorkspaces:
		w, err := readWorkspaces(fr)
		if err != nil {
			return Frame{}, err
		}
		return Frame{Workspaces: w}, nil
	case markerDiagnostics:
		d, err := readDiagnosticsRequest(fr)
		if err != nil {
			return Frame{}, err
		}
		return Frame{Diagnostics: d}, nil
	case markerProbes:
		p, err := readProbes(fr)
		if err != nil {
			return Frame{}, err
		}
		return Frame{Probes: p}, nil
	case markerInvitation:
		req, err := readInvitationRequest(fr)
		if err != nil {
			return Frame{}, err
		}
		return Frame{Invitation: &req}, nil
	default:
		return Frame{}, fmt.Errorf("hubsync: bad frame marker %q", marker)
	}
}

func replyHead(fr *frameReader) (byte, error) {
	marker, err := fr.u8()
	if err != nil {
		return 0, err
	}
	version, err := fr.u8()
	if err != nil {
		return 0, err
	}
	if version != ProtocolVersion {
		return 0, fmt.Errorf("%w: reply carries version %d, want %d",
			ErrVersion, version, ProtocolVersion)
	}
	return marker, nil
}

func readErrorFrame(fr *frameReader) (*Error, error) {
	code, err := fr.u8()
	if err != nil {
		return nil, err
	}
	msgLen, err := fr.u16()
	if err != nil {
		return nil, err
	}
	msg, err := fr.bytes(uint32(msgLen), maxMessageLen, "error message")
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

func WriteCapabilities(w io.Writer, caps Capabilities) error {
	if caps == 0 {
		return fmt.Errorf("hubsync: capability frame offers no capabilities")
	}
	head := []byte{markerCaps, ProtocolVersion}
	head = binary.BigEndian.AppendUint16(head, uint16(caps))
	if _, err := w.Write(head); err != nil {
		return fmt.Errorf("hubsync: write capabilities: %w", err)
	}
	return nil
}

func WriteWelcome(w io.Writer, caps Capabilities) error {
	head := []byte{markerWelcome, ProtocolVersion}
	head = binary.BigEndian.AppendUint16(head, uint16(caps))
	if _, err := w.Write(head); err != nil {
		return fmt.Errorf("hubsync: write welcome: %w", err)
	}
	return nil
}

func ReadWelcome(r io.Reader) (Capabilities, *Error, error) {
	fr := &frameReader{r: r}
	marker, err := replyHead(fr)
	if err != nil {
		return 0, nil, err
	}
	switch marker {
	case markerWelcome:
		caps, err := fr.u16()
		if err != nil {
			return 0, nil, err
		}
		return Capabilities(caps), nil, nil
	case markerError:
		perr, err := readErrorFrame(fr)
		if err != nil {
			return 0, nil, err
		}
		return 0, perr, nil
	default:
		return 0, nil, fmt.Errorf("hubsync: bad welcome marker %q", marker)
	}
}

func WriteError(w io.Writer, code ErrorCode, msg string) error {
	head := []byte{markerError, ProtocolVersion, byte(code)}
	msg = truncate(msg, maxMessageLen)
	head = appendLen16(head, msg)
	head = append(head, msg...)
	if _, err := w.Write(head); err != nil {
		return fmt.Errorf("hubsync: write error frame: %w", err)
	}
	return nil
}

func writePayload(w io.Writer, marker byte, payload []byte) error {
	head := []byte{marker, ProtocolVersion}
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(payload)))
	head = append(head, length[:]...)
	head = append(head, payload...)
	_, err := w.Write(head)
	return err
}

func appendLen16(buf []byte, s string) []byte {
	var l [2]byte
	binary.BigEndian.PutUint16(l[:], uint16(len(s)))
	return append(buf, l[:]...)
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
