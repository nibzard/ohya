package replica

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/nibzard/ohya/internal/durablefile"
)

type Attempt struct {
	AtMS  int64  `json:"at_ms"`
	OK    bool   `json:"ok"`
	Code  string `json:"code,omitempty"`
	Hint  string `json:"hint,omitempty"`
	Since int64  `json:"since_ms"`
}

func AttemptPath(dir string) string {
	return filepath.Join(dir, "last_attempt.json")
}

func LoadAttempt(dir string) (Attempt, error) {
	raw, err := os.ReadFile(AttemptPath(dir))
	if err != nil {
		return Attempt{}, err
	}
	var a Attempt
	if err := json.Unmarshal(raw, &a); err != nil {
		return Attempt{}, err
	}
	return a, nil
}

func SaveAttempt(dir string, a Attempt) error {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return durablefile.Write(AttemptPath(dir), append(b, '\n'))
}
