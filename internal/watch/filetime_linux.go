package watch

import (
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func platformFileChangeTime(info fs.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ctim.Nano()
	}
	return 0
}

func platformFileBirthTime(path string, ino uint64) int64 {
	found, born := statxBirthTime(unix.AT_FDCWD, path, unix.AT_STATX_SYNC_AS_STAT)
	if found != ino {
		return 0
	}
	return born
}

func platformFileBirthTimeOf(f *os.File) int64 {
	_, born := statxBirthTime(int(f.Fd()), "", unix.AT_EMPTY_PATH|unix.AT_STATX_SYNC_AS_STAT)
	return born
}

func statxBirthTime(dirfd int, path string, flags int) (ino uint64, born int64) {
	var stx unix.Statx_t
	mask := unix.STATX_BASIC_STATS | unix.STATX_BTIME
	if err := unix.Statx(dirfd, path, flags, mask, &stx); err != nil {
		return 0, 0
	}
	if stx.Mask&unix.STATX_BTIME == 0 {
		return stx.Ino, 0
	}
	return stx.Ino, stx.Btime.Sec*1e9 + int64(stx.Btime.Nsec)
}
