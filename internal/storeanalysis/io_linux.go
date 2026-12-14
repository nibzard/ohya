package storeanalysis

import (
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func init() {
	evictScratch = func(path string) error {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		return unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
	}
	processIO = func() *IOBytes {
		raw, err := os.ReadFile("/proc/self/io")
		if err != nil {
			return nil
		}
		var v IOBytes
		found := 0
		for line := range strings.SplitSeq(string(raw), "\n") {
			key, value, _ := strings.Cut(line, ": ")
			if key != "read_bytes" && key != "write_bytes" {
				continue
			}
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return nil
			}
			if key == "read_bytes" {
				v.Read = n
			} else {
				v.Written = n
			}
			found++
		}
		if found != 2 {
			return nil
		}
		return &v
	}
}
