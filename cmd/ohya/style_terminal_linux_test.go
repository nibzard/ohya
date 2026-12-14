package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func openTerminalPair(t *testing.T, columns uint16) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open the master of a pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("unlock the pseudo-terminal: %v", err)
	}
	number, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("read the number of the pseudo-terminal: %v", err)
	}
	slave, err = os.OpenFile(filepath.Join("/dev/pts", fmt.Sprint(number)), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open the slave of the pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { _ = slave.Close() })
	if err := unix.IoctlSetWinsize(int(slave.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 24, Col: columns}); err != nil {
		t.Fatalf("set the size of the pseudo-terminal: %v", err)
	}
	return master, slave
}

func TestWriteWrappedKeepsTheIndentOnATerminal(t *testing.T) {
	master, slave := openTerminalPair(t, 40)
	t.Setenv("COLUMNS", "")
	t.Setenv("NO_COLOR", "1")

	received := make(chan string, 1)
	go func() {
		var raw strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			raw.Write(buf[:n])
			out := strings.ReplaceAll(raw.String(), "\r\n", "\n")
			if strings.HasSuffix(out, "done\n") || err != nil {
				received <- out
				return
			}
		}
	}()
	writeWrapped(slave, func(w io.Writer) {
		fmt.Fprintln(w, "short line")
		fmt.Fprintf(w, "  %s\n", strings.Repeat("word ", 12))
		fmt.Fprintln(w, "done")
	})
	var out string
	select {
	case out = <-received:
	case <-time.After(10 * time.Second):
		t.Fatal("the pseudo-terminal did not return the output")
	}

	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 4 || lines[0] != "short line" || lines[3] != "done" {
		t.Fatalf("lines = %q; want the short line, the long line in two lines, and the end marker", lines)
	}
	if !strings.HasPrefix(lines[1], "  word") || strings.HasPrefix(lines[1], "   ") ||
		!strings.HasPrefix(lines[2], "    word") || strings.HasPrefix(lines[2], "     ") {
		t.Fatalf("lines = %q; want the wrapped line at its indent of two spaces and the next line at four", lines)
	}
	for _, line := range lines[1:3] {
		if strings.TrimRight(line, " ") != line || visibleWidth(line) > 40 {
			t.Fatalf("line %q must hold no trailing space and must fit 40 columns", line)
		}
	}
	if got := strings.Count(strings.Join(lines[1:3], " "), "word"); got != 12 {
		t.Fatalf("the wrapped lines hold %d words; want 12", got)
	}
}
