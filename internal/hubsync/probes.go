package hubsync

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/nibzard/ohya/internal/store"
)

type Probes struct {
	DeviceID  string
	SourceIDs []string
}

const (
	ProbeUnknown   = store.SourceProbeUnknown
	ProbeKnown     = store.SourceProbeKnown
	ProbeOwnership = store.SourceProbeOwnership
	ProbePurged    = store.SourceProbePurged
)

type ProbesReply struct {
	Entries []store.SourceProbe
}

func readProbes(fr *frameReader) (*Probes, error) {
	var p Probes
	var err error
	if p.DeviceID, err = fr.str16(maxDeviceIDLen, "device ID"); err != nil {
		return nil, err
	}
	count, err := fr.u16()
	if err != nil {
		return nil, err
	}
	if count == 0 {
		return nil, fmt.Errorf("hubsync: probes frame carries no sources")
	}
	if count > MaxProbes {
		return nil, fmt.Errorf("%w: probes frame carries %d sources, want at most %d", ErrTooLarge, count, MaxProbes)
	}
	p.SourceIDs = make([]string, 0, min(int(count), 512))
	for range count {
		id, err := fr.str16(maxSourceIDLen, "source ID")
		if err != nil {
			return nil, err
		}
		p.SourceIDs = append(p.SourceIDs, id)
	}
	return &p, nil
}

func WriteProbes(w io.Writer, p Probes) error {
	if err := checkFields("probes frame", []boundedField{{p.DeviceID, maxDeviceIDLen, "device ID"}}); err != nil {
		return err
	}
	switch {
	case len(p.SourceIDs) == 0:
		return fmt.Errorf("hubsync: probes frame carries no sources")
	case len(p.SourceIDs) > MaxProbes:
		return fmt.Errorf("%w: %d probes, want at most %d", ErrTooLarge, len(p.SourceIDs), MaxProbes)
	}
	head := make([]byte, 0, 6+len(p.DeviceID)+len(p.SourceIDs)*34)
	head = append(head, markerProbes, ProtocolVersion)
	head = appendStr16(head, p.DeviceID)
	head = binary.BigEndian.AppendUint16(head, uint16(len(p.SourceIDs)))
	for _, id := range p.SourceIDs {
		if err := checkFields("probes frame", []boundedField{{id, maxSourceIDLen, "source ID"}}); err != nil {
			return err
		}
		head = appendStr16(head, id)
	}
	return writeFrame(w, "probes", head)
}

func checkProbe(e store.SourceProbe) error {
	switch e.Status {
	case store.SourceProbeUnknown, store.SourceProbeKnown, store.SourceProbeOwnership, store.SourceProbePurged:
	default:
		return fmt.Errorf("hubsync: probe entry carries unknown status %d", e.Status)
	}
	if e.Cursor < 0 || (e.Status != store.SourceProbeKnown && e.Cursor != 0) {
		return fmt.Errorf("hubsync: probe entry cursor %d is invalid for status %d", e.Cursor, e.Status)
	}
	return nil
}

func WriteProbesReply(w io.Writer, r ProbesReply) error {
	if len(r.Entries) == 0 {
		return fmt.Errorf("hubsync: probes reply carries no entries")
	}
	if len(r.Entries) > MaxProbes {
		return fmt.Errorf("%w: %d probe entries, want at most %d", ErrTooLarge, len(r.Entries), MaxProbes)
	}
	head := make([]byte, 0, 4+len(r.Entries)*11)
	head = append(head, markerProbesReply, ProtocolVersion)
	head = binary.BigEndian.AppendUint16(head, uint16(len(r.Entries)))
	for _, e := range r.Entries {
		if err := checkProbe(e); err != nil {
			return err
		}
		head = append(head, byte(e.Status))
		head = binary.BigEndian.AppendUint64(head, uint64(e.Cursor))
		head = appendStr16(head, truncate(e.Message, maxMessageLen))
	}
	return writeFrame(w, "probes reply", head)
}

func ReadProbesReply(r io.Reader) (ProbesReply, *Error, error) {
	return readReply(r, markerProbesReply, "probes reply", readProbeEntries)
}

func readProbeEntries(fr *frameReader) (ProbesReply, error) {
	count, err := fr.u16()
	if err != nil {
		return ProbesReply{}, err
	}
	if count == 0 {
		return ProbesReply{}, fmt.Errorf("hubsync: probes reply carries no entries")
	}
	if count > MaxProbes {
		return ProbesReply{}, fmt.Errorf("%w: reply carries %d probe entries, want at most %d", ErrTooLarge, count, MaxProbes)
	}
	entries := make([]store.SourceProbe, 0, min(int(count), 512))
	for range count {
		status, err := fr.u8()
		if err != nil {
			return ProbesReply{}, err
		}
		cursor, err := fr.i64()
		if err != nil {
			return ProbesReply{}, err
		}
		entry := store.SourceProbe{Status: store.SourceProbeStatus(status), Cursor: cursor}
		if err := checkProbe(entry); err != nil {
			return ProbesReply{}, err
		}
		message, err := fr.bytes16(maxMessageLen, "probe message")
		if err != nil {
			return ProbesReply{}, err
		}
		entry.Message = string(message)
		entries = append(entries, entry)
	}
	return ProbesReply{Entries: entries}, nil
}
