package hubsync

import (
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
	if reg.Path, err = fr.str32(maxPathLen, "path"); err != nil {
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
	if sw.Path, err = fr.str32(maxPathLen, "path"); err != nil {
		return nil, err
	}
	return &sw, nil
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
	head = appendStr16(head, r.DeviceID)
	head = appendStr16(head, r.SourceID)
	head = appendStr16(head, r.Agent)
	head = appendStr32(head, r.Path)
	return writeFrame(w, "registration", head)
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
	head = appendStr16(head, sw.DeviceID)
	head = appendStr16(head, sw.SourceID)
	head = appendStr32(head, sw.Path)
	return writeFrame(w, "source workspace", head)
}
