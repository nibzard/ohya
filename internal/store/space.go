package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

var ErrReDeriveSpace = errors.New("insufficient free space for the re-derive pass")

const reDeriveSpaceMarginBytes = 64 << 20

type ReDeriveSpace struct {
	Size           uint64
	DatabaseDir    string
	DatabaseFree   uint64
	TempDir        string
	TempFree       uint64
	SameFilesystem bool
}

func (s ReDeriveSpace) Required() uint64 {
	return s.Size + s.Size/10 + reDeriveSpaceMarginBytes
}

func (s ReDeriveSpace) Check() error {
	need := s.Required()
	if s.SameFilesystem {
		if s.DatabaseFree < 2*need {
			return fmt.Errorf("%w: the write-ahead log and the SQLite temporary files share the filesystem of %s and need about %s, but %s is free; free space, or rerun with --temp-dir on another filesystem",
				ErrReDeriveSpace, s.DatabaseDir, FormatBytes(int64(2*need)), FormatBytes(int64(s.DatabaseFree)))
		}
		return nil
	}
	if s.DatabaseFree < need {
		return fmt.Errorf("%w: the write-ahead log needs about %s next to the database in %s, but %s is free; free space there",
			ErrReDeriveSpace, FormatBytes(int64(need)), s.DatabaseDir, FormatBytes(int64(s.DatabaseFree)))
	}
	if s.TempFree < need {
		return fmt.Errorf("%w: the SQLite temporary files need about %s in %s, but %s is free; free space, or rerun with --temp-dir on another filesystem",
			ErrReDeriveSpace, FormatBytes(int64(need)), s.TempDir, FormatBytes(int64(s.TempFree)))
	}
	return nil
}

func MeasureReDeriveSpace(database string) (ReDeriveSpace, error) {
	info, err := os.Lstat(database)
	if err != nil {
		return ReDeriveSpace{}, err
	}
	size := uint64(info.Size())
	if wal, err := os.Lstat(database + "-wal"); err == nil && wal.Mode().IsRegular() {
		size += uint64(wal.Size())
	}
	space := ReDeriveSpace{Size: size, DatabaseDir: filepath.Dir(database), TempDir: SQLiteTempDir()}
	if space.TempDir == "" {
		return ReDeriveSpace{}, errors.New("no writable directory for SQLite temporary files; set SQLITE_TMPDIR")
	}
	if space.DatabaseFree, err = FreeBytes(space.DatabaseDir); err != nil {
		return ReDeriveSpace{}, err
	}
	if space.TempFree, err = FreeBytes(space.TempDir); err != nil {
		return ReDeriveSpace{}, err
	}
	same, err := sameDevice(space.DatabaseDir, space.TempDir)
	if err != nil {
		return ReDeriveSpace{}, err
	}
	space.SameFilesystem = same
	return space, nil
}

func SQLiteTempDir() string {
	for _, dir := range []string{os.Getenv("SQLITE_TMPDIR"), os.Getenv("TMPDIR"), "/var/tmp", "/usr/tmp", "/tmp", "."} {
		if dir == "" {
			continue
		}
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		if unix.Access(dir, unix.W_OK|unix.X_OK) != nil {
			continue
		}
		return dir
	}
	return ""
}

func FreeBytes(path string) (uint64, error) {
	for {
		var stat syscall.Statfs_t
		err := syscall.Statfs(path, &stat)
		if err == nil {
			return stat.Bavail * uint64(stat.Bsize), nil
		}
		if !os.IsNotExist(err) {
			return 0, err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return 0, err
		}
		path = parent
	}
}

func sameDevice(a, b string) (bool, error) {
	var sa, sb syscall.Stat_t
	if err := syscall.Stat(a, &sa); err != nil {
		return false, err
	}
	if err := syscall.Stat(b, &sb); err != nil {
		return false, err
	}
	return sa.Dev == sb.Dev, nil
}

func FormatBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%d KB", (n+1023)/1024)
	}
}
