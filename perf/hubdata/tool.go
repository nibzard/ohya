package hubdata

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
)

const codecModule = "github.com/klauspost/compress"

func DefaultDB() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".ohya", "hub.db")
}

func TempDir(program string) (string, error) {
	prefix := os.Getenv("LOOPER_RESOURCE_PREFIX")
	if prefix == "" {
		prefix = "ohya"
	}
	return os.MkdirTemp("", prefix+"-"+program+"-")
}

func ScratchDir(dir, program string) (string, func(), error) {
	if dir != "" {
		return dir, func() {}, os.MkdirAll(dir, 0o700)
	}
	dir, err := TempDir(program)
	if err != nil {
		return "", nil, err
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

func PublishReport(out, text string) error {
	fmt.Print(text)
	if out == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	return os.WriteFile(out, []byte(text), 0o644)
}

func CodecVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return codecModule + " (version unknown)"
	}
	for _, dep := range info.Deps {
		if dep.Path == codecModule {
			return fmt.Sprintf("%s %s, %s", codecModule, dep.Version, info.GoVersion)
		}
	}
	return fmt.Sprintf("%s (not in build info), %s", codecModule, info.GoVersion)
}
