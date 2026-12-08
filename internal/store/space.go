package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

var ErrReDeriveSpace = errors.New("insufficient free space for the re-derive pass")

var ErrQuotaExceeded = errors.New("store: hub storage quota exceeded")

func DatabaseBytes(dbPath string) (int64, error) {
	if dbPath == "" {
		return 0, errors.New("store: database path is empty")
	}
	var total int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Stat(dbPath + suffix)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return 0, err
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
	}
	return total, nil
}

const reDeriveSpaceMarginBytes = 64 << 20

const reDeriveChunkFactor = 4

func reDeriveChunkNeed(chunkBytes uint64) uint64 {
	return reDeriveChunkFactor*chunkBytes + reDeriveSpaceMarginBytes
}

func insufficientReDeriveSpace(database string, chunkBytes, free uint64) error {
	return fmt.Errorf("%w: a chunk of about %s needs about %s next to the database in %s, but %s is free; free space there, then rerun",
		ErrReDeriveSpace, FormatBytes(int64(chunkBytes)), FormatBytes(int64(reDeriveChunkNeed(chunkBytes))),
		filepath.Dir(database), FormatBytes(int64(free)))
}

func (d *DB) reDeriveFree() (uint64, error) {
	free, err := FreeBytes(filepath.Dir(d.path))
	if err != nil {
		return 0, fmt.Errorf("store: re-derive: measure free space: %w", err)
	}
	return free, nil
}

func (d *DB) requireReDeriveRoom(chunkBytes uint64) error {
	free, err := d.reDeriveFree()
	if err != nil {
		return err
	}
	if free < reDeriveChunkNeed(chunkBytes) {
		return insufficientReDeriveSpace(d.path, chunkBytes, free)
	}
	return nil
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
