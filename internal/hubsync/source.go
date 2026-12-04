package hubsync

import (
	"encoding/binary"
	"fmt"
	"io"
)

type Registration struct {
	DeviceID string
	SourceID string
	Agent    string
	Path     string
}

type SourceWorkspace struct {
	DeviceID string
	SourceID string
	Path     string
}

func readRegistration(fr *frameReader) (*Registration, error) {
	var reg Registration
	var err error
	if reg.DeviceID, err = fr.str16(maxDeviceIDLen, "device ID"); err != nil {
		return nil, err
	}
	if reg.SourceID, err = fr.str16(maxSourceIDLen, "source ID"); err != nil {
		return nil, err
	}
	if reg.Agent, err = fr.str16(maxAgentLen, "agent name"); err != nil {
		return nil, err
	}
	if reg.Path, err = readPath(fr); err != nil {
		return nil, err
	}
	return &reg, nil
}

func readSourceWorkspace(fr *frameReader) (*SourceWorkspace, error) {
	var sw SourceWorkspace
	var err error
	if sw.DeviceID, err = fr.str16(maxDeviceIDLen, "device ID"); err != nil {
		return nil, err
	}
	if sw.SourceID, err = fr.str16(maxSourceIDLen, "source ID"); err != nil {
		return nil, err
	}
	if sw.Path, err = readPath(fr); err != nil {
		return nil, err
	}
	return &sw, nil
}

func readPath(fr *frameReader) (string, error) {
	pathLen, err := fr.u32()
	if err != nil {
		return "", err
	}
	path, err := fr.bytes(pathLen, maxPathLen, "path")
	if err != nil {
		return "", err
	}
	if len(path) == 0 {
		return "", fmt.Errorf("hubsync: frame has an empty path")
	}
	return string(path), nil
}

func WriteRegistration(w io.Writer, r Registration) error {
	if err := checkFields("registration", []boundedField{
		{r.DeviceID, maxDeviceIDLen, "device ID"},
		{r.SourceID, maxSourceIDLen, "source ID"},
		{r.Agent, maxAgentLen, "agent name"},
		{r.Path, maxPathLen, "path"},
	}); err != nil {
		return err
	}
	head := []byte{markerRegistration, ProtocolVersion}
	head = appendLen16(head, r.DeviceID)
	head = append(head, r.DeviceID...)
	head = appendLen16(head, r.SourceID)
	head = append(head, r.SourceID...)
	head = appendLen16(head, r.Agent)
	head = append(head, r.Agent...)
	head = binary.BigEndian.AppendUint32(head, uint32(len(r.Path)))
	head = append(head, r.Path...)
	if _, err := w.Write(head); err != nil {
		return fmt.Errorf("hubsync: write registration: %w", err)
	}
	return nil
}

func WriteSourceWorkspace(w io.Writer, sw SourceWorkspace) error {
	if err := checkFields("source workspace", []boundedField{
		{sw.DeviceID, maxDeviceIDLen, "device ID"},
		{sw.SourceID, maxSourceIDLen, "source ID"},
		{sw.Path, maxPathLen, "path"},
	}); err != nil {
		return err
	}
	head := []byte{markerSourceWorkspace, ProtocolVersion}
	head = appendLen16(head, sw.DeviceID)
	head = append(head, sw.DeviceID...)
	head = appendLen16(head, sw.SourceID)
	head = append(head, sw.SourceID...)
	head = binary.BigEndian.AppendUint32(head, uint32(len(sw.Path)))
	head = append(head, sw.Path...)
	if _, err := w.Write(head); err != nil {
		return fmt.Errorf("hubsync: write source workspace: %w", err)
	}
	return nil
}
