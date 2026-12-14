package storeanalysis

import (
	"runtime"
	"runtime/debug"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/nibzard/ohya/internal/buildinfo"
)

type Environment struct {
	StartedUTC                                           time.Time
	Revision, Dirty, Go, OS, Arch, SQLite, Zstd, Storage string
	CPUs, Procs                                          int
	GoMemoryLimit                                        int64
}

func environment(disk bool) Environment {
	_, rev, dirty, goVersion := buildinfo.Identity()
	sqlite, _, _ := sqlite3.Version()
	storage := "memory"
	if disk {
		storage = "WAL, synchronous=FULL, cache_size=-8192, mmap_size=0, wal_autocheckpoint=0, passive checkpoints"
	}
	return Environment{StartedUTC: time.Now().UTC(), Revision: rev, Dirty: dirty, Go: goVersion, OS: runtime.GOOS, Arch: runtime.GOARCH, SQLite: sqlite, Zstd: "SpeedBetterCompression", Storage: storage, CPUs: runtime.NumCPU(), Procs: runtime.GOMAXPROCS(0), GoMemoryLimit: debug.SetMemoryLimit(-1)}
}
