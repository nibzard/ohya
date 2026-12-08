package replica

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nibzard/ohya/internal/durablefile"
)

const FormatVersion = 1

type Config struct {
	EndpointURL string `json:"endpoint_url"`
	HubID       string `json:"hub_id"`
	Token       string `json:"token"`
}

type State struct {
	HubID           string `json:"hub_id"`
	EndpointURL     string `json:"endpoint_url"`
	Generation      uint64 `json:"generation"`
	FormatVersion   int    `json:"format_version"`
	SchemaVersion   int    `json:"schema_version"`
	AppliedPosition uint64 `json:"applied_position"`
	AppliedAtMS     int64  `json:"applied_at_ms"`
	CommittedAtMS   int64  `json:"committed_at_ms"`
	DBSHA256        string `json:"db_sha256"`
}

func DBPath(dir string) string {
	return filepath.Join(dir, "replica.db")
}

func ConfigPath(dir string) string {
	return filepath.Join(dir, "replica_config.json")
}

func StatePath(dir string) string {
	return filepath.Join(dir, "replica_state.json")
}

func LoadConfig(dir string) (Config, error) {
	raw, err := os.ReadFile(ConfigPath(dir))
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, err
	}
	cfg.EndpointURL = strings.TrimRight(strings.TrimSpace(cfg.EndpointURL), "/")
	if cfg.EndpointURL == "" || cfg.HubID == "" || cfg.Token == "" {
		return Config{}, errors.New("replica: incomplete replica configuration")
	}
	return cfg, nil
}

func SaveConfig(dir string, cfg Config) error {
	cfg.EndpointURL = strings.TrimRight(strings.TrimSpace(cfg.EndpointURL), "/")
	if cfg.EndpointURL == "" || cfg.HubID == "" || cfg.Token == "" {
		return errors.New("replica: endpoint_url, hub_id, and token are required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return durablefile.Write(ConfigPath(dir), b)
}

func LoadState(dir string) (State, error) {
	raw, err := os.ReadFile(StatePath(dir))
	if err != nil {
		return State{}, err
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return State{}, err
	}
	return st, nil
}

func SaveState(dir string, st State) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return durablefile.Write(StatePath(dir), b)
}

func AgeSeconds(st State, now time.Time) int64 {
	if st.CommittedAtMS <= 0 && st.AppliedAtMS <= 0 {
		return 0
	}
	ref := st.CommittedAtMS
	if ref <= 0 {
		ref = st.AppliedAtMS
	}
	diff := now.UnixMilli() - ref
	if diff <= 0 {
		return 0
	}
	return diff / 1000
}
