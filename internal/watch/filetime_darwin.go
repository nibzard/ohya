package watch

import (
	"io/fs"
	"os"
	"syscall"
)

func platformFileChangeTime(info fs.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ctimespec.Nano()
	}
	return 0
}

func platformFileBirthTime(path string, ino uint64) int64 {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil || uint64(st.Ino) != ino {
		return 0
	}
	return statBirthTime(&st)
}

func platformFileBirthTimeOf(f *os.File) int64 {
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		return 0
	}
	return statBirthTime(&st)
}

func statBirthTime(st *syscall.Stat_t) int64 {
	if st.Birthtimespec.Sec < 0 {
		return 0
	}
	return st.Birthtimespec.Nano()
}
