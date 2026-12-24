package device

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nibzard/ohya/internal/durablefile"
)

const HubIDFileName = "hub-id.json"

const hubIDVersion = 1

const maxHubIDBytes = 256

type hubIDFile struct {
	Version int    `json:"version"`
	HubID   string `json:"hub_id"`
}

func SaveHubID(dir, hubID string) error {
	hubID = strings.TrimSpace(hubID)
	if hubID == "" {
		return errors.New("device: save hub id: the id is empty")
	}
	if len(hubID) > maxHubIDBytes {
		return fmt.Errorf("device: save hub id: length %d is above %d", len(hubID), maxHubIDBytes)
	}
	data, err := json.MarshalIndent(hubIDFile{Version: hubIDVersion, HubID: hubID}, "", "  ")
	if err != nil {
		return fmt.Errorf("device: encode hub id: %w", err)
	}
	return durablefile.Write(filepath.Join(dir, HubIDFileName), append(data, '\n'))
}

func LoadHubID(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, HubIDFileName))
	if err != nil {
		return "", err
	}
	var file hubIDFile
	if err := json.Unmarshal(data, &file); err != nil {
		return "", fmt.Errorf("device: parse hub id: %w", err)
	}
	if file.Version != hubIDVersion {
		return "", fmt.Errorf("device: hub id version %d, want %d", file.Version, hubIDVersion)
	}
	return strings.TrimSpace(file.HubID), nil
}
