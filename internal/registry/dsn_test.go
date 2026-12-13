package registry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOpenKeepsTheRegistryInItsStateDirectory(t *testing.T) {
	base := t.TempDir()
	names := []string{"hub#1", "hub?ask", "hub%41", "hub plain"}
	slices.Sort(names)
	var first *DB
	for _, name := range names {
		path := filepath.Join(base, name, FileName)
		db, err := Open(path)
		if err != nil {
			t.Fatalf("Open(%q) = %v", path, err)
		}
		defer db.Close()
		if name == names[0] {
			first = db
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("the registry is not at %s: %v", path, err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("registry %s has mode %v; want a regular file for the owner only", path, info.Mode())
		}
	}

	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, entry := range entries {
		found = append(found, entry.Name())
	}
	if strings.Join(found, ",") != strings.Join(names, ",") {
		t.Fatalf("%s holds %v; want only the state directories %v", base, found, names)
	}

	const deviceID = "0123456789abcdef0123456789abcdef"
	pairTestDevice(t, first, deviceID)
	other, err := Open(filepath.Join(base, names[1], FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.Authorize(context.Background(), deviceID); !errors.Is(err, ErrDeviceUnknown) {
		t.Fatalf("a registry in a second state directory knows the device of the first: %v", err)
	}
	if err := first.Authorize(context.Background(), deviceID); err != nil {
		t.Fatalf("the first registry lost its device: %v", err)
	}
}
