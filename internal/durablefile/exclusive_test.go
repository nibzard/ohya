package durablefile

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestCreateExclusiveMakesFileWithoutLeftovers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	created, err := CreateExclusive(path, []byte("first"))
	if err != nil {
		t.Fatalf("CreateExclusive: %v", err)
	}
	if !created {
		t.Fatal("created = false, want true for a missing file")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "first" {
		t.Fatalf("content = %q, want %q", got, "first")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("permissions = %o, want 600", perm)
	}
	assertOnlyFile(t, dir, "state.json")
}

func TestCreateExclusiveKeepsTheFileThatExists(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("winner"), 0o600); err != nil {
		t.Fatalf("write the first file: %v", err)
	}

	created, err := CreateExclusive(path, []byte("loser"))
	if err != nil {
		t.Fatalf("CreateExclusive: %v", err)
	}
	if created {
		t.Fatal("created = true, want false for a file that exists")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "winner" {
		t.Fatalf("content = %q, want %q", got, "winner")
	}
	assertOnlyFile(t, dir, "state.json")
}

func TestCreateExclusiveLetsOneStarterWin(t *testing.T) {
	const trials, starters = 20, 8
	for trial := range trials {
		dir := t.TempDir()
		path := filepath.Join(dir, "state.json")
		contents := make([][]byte, starters)
		complete := make(map[string]bool, starters)
		for g := range contents {
			contents[g] = bytes.Repeat([]byte{byte('a' + g)}, 256<<10)
			complete[string(contents[g])] = true
		}
		var wins [starters]bool
		start := make(chan struct{})
		var racers sync.WaitGroup
		for g := range starters {
			racers.Add(1)
			go func(g int) {
				defer racers.Done()
				<-start
				created, err := CreateExclusive(path, contents[g])
				if err != nil {
					t.Errorf("trial %d, starter %d: %v", trial, g, err)
					return
				}
				wins[g] = created
			}(g)
		}
		stop := make(chan struct{})
		var reader sync.WaitGroup
		reader.Add(1)
		go func() {
			defer reader.Done()
			<-start
			for {
				select {
				case <-stop:
					return
				default:
				}
				got, err := os.ReadFile(path)
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					t.Errorf("trial %d: read during the race: %v", trial, err)
					return
				}
				if !complete[string(got)] {
					t.Errorf("trial %d: a reader saw %d bytes that no starter wrote", trial, len(got))
					return
				}
			}
		}()
		close(start)
		racers.Wait()
		close(stop)
		reader.Wait()
		winners, winner := 0, -1
		for g, won := range wins {
			if !won {
				continue
			}
			winners++
			winner = g
		}
		if winners != 1 {
			t.Fatalf("trial %d: %d starters created %s, want 1", trial, winners, path)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("trial %d: ReadFile: %v", trial, err)
		}
		if !bytes.Equal(got, contents[winner]) {
			t.Fatalf("trial %d: %s holds content that the winner did not write", trial, path)
		}
		assertOnlyFile(t, dir, "state.json")
	}
}

func TestCreateExclusiveFailsOnMissingDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent", "state.json")
	created, err := CreateExclusive(path, []byte("x"))
	if err == nil || created {
		t.Fatalf("created, err = %v, %v; want an error for a missing directory", created, err)
	}
}

func assertOnlyFile(t *testing.T, dir, name string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != name {
		t.Fatalf("directory holds %v, want only %s", entries, name)
	}
}
