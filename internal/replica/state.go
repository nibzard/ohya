package replica

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nibzard/ohya/internal/durablefile"
)

const FormatVersion = 1

const pendingSuffix = ".next"

type Config struct {
	EndpointURL string `json:"endpoint_url"`
	HubID       string `json:"hub_id"`
	Token       string `json:"token"`
	TokenID     string `json:"token_id,omitempty"`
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
	DBBytes         int64  `json:"db_bytes,omitempty"`
	DBMTimeNS       int64  `json:"db_mtime_ns,omitempty"`
}

type DBFileID struct {
	Dev uint64 `json:"dev"`
	Ino uint64 `json:"ino"`
}

type pendingState struct {
	State
	File DBFileID `json:"file"`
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

func nextStatePath(dir string) string {
	return StatePath(dir) + pendingSuffix
}

func identityOf(info fs.FileInfo) (DBFileID, bool) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return DBFileID{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}, true
	}
	return DBFileID{}, false
}

func writePendingState(dir string, st State, id DBFileID) error {
	raw, err := json.Marshal(pendingState{State: st, File: id})
	if err != nil {
		return err
	}
	return durablefile.Write(nextStatePath(dir), raw)
}

func commitPendingState(dir string) error {
	if err := os.Rename(nextStatePath(dir), StatePath(dir)); err != nil {
		return err
	}
	return syncDir(dir)
}

func recoverPendingState(dir string) error {
	path := nextStatePath(dir)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var p pendingState
	if json.Unmarshal(raw, &p) == nil && pendingDescribes(dir, p) {
		return commitPendingState(dir)
	}
	return os.Remove(path)
}

func pendingDescribes(dir string, p pendingState) bool {
	info, err := os.Stat(DBPath(dir))
	if err != nil || info.Size() != p.DBBytes || info.ModTime().UnixNano() != p.DBMTimeNS {
		return false
	}
	id, ok := identityOf(info)
	return ok && id == p.File
}

var ErrSyncInProgress = errors.New("replica: another sync of this replica is in progress")

func lockSync(dir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, "replica.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, ErrSyncInProgress
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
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
