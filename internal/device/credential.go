package device

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const CredentialFileName = "credential.json"

const credentialVersion = 1

const maxSecretLen = 128

var ErrCredentialUnusable = errors.New("device: credential file exists but cannot be used; restore it, or ask the hub to revoke this device identity and re-pair with a new one")

var ErrIdentityMismatch = errors.New("device: identity file and credential name different devices")

type Credential struct {
	DeviceID string
	Secret   string
}

type credentialFile struct {
	Version  int    `json:"version"`
	DeviceID string `json:"device_id"`
	Secret   string `json:"secret"`
}

func SaveCredential(dir string, c Credential) error {
	if !ValidID(c.DeviceID) {
		return fmt.Errorf("device: save credential: device ID %q is not a valid identity", c.DeviceID)
	}
	if c.Secret == "" || len(c.Secret) > maxSecretLen {
		return fmt.Errorf("device: save credential: secret length %d is empty or above %d", len(c.Secret), maxSecretLen)
	}
	return save(dir, CredentialFileName, credentialFile{Version: credentialVersion, DeviceID: c.DeviceID, Secret: c.Secret})
}

func LoadCredential(dir string) (Credential, error) {
	path := filepath.Join(dir, CredentialFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		return Credential{}, err
	}
	var file credentialFile
	if err := json.Unmarshal(data, &file); err != nil {
		return Credential{}, fmt.Errorf("%w: parse %s: %v", ErrCredentialUnusable, path, err)
	}
	if file.Version != credentialVersion {
		return Credential{}, fmt.Errorf("%w: %s has version %d, want %d",
			ErrCredentialUnusable, path, file.Version, credentialVersion)
	}
	if !ValidID(file.DeviceID) || file.Secret == "" || len(file.Secret) > maxSecretLen {
		return Credential{}, fmt.Errorf("%w: %s holds no valid credential", ErrCredentialUnusable, path)
	}
	return Credential{DeviceID: file.DeviceID, Secret: file.Secret}, nil
}

func CheckPairedIdentity(dir string, cred Credential) error {
	id, err := Load(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case id != cred.DeviceID:
		return fmt.Errorf("%w: %s holds device %s, but %s is paired as device %s",
			ErrIdentityMismatch, FileName, id, CredentialFileName, cred.DeviceID)
	}
	return nil
}
