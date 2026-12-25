package durablefile

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

func Write(path string, data []byte) error {
	return WriteMode(path, data, 0o600)
}

func WriteMode(path string, data []byte, mode os.FileMode) error {
	name, err := writeTemporary(path, data, mode)
	if err != nil {
		return err
	}
	if err := Replace(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func Replace(from, path string) error {
	if err := os.Rename(from, path); err != nil {
		return fmt.Errorf("durablefile: replace %s: %w", path, err)
	}
	return SyncDir(filepath.Dir(path))
}

func CopyExclusive(source, destination string, mode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	return errors.Join(copyErr, output.Sync(), output.Close())
}

func CreateExclusive(path string, data []byte) (bool, error) {
	name, err := writeTemporary(path, data, 0o600)
	if err != nil {
		return false, err
	}
	if err := os.Link(name, path); err != nil {
		_ = os.Remove(name)
		if errors.Is(err, fs.ErrExist) {
			return false, nil
		}
		return false, fmt.Errorf("durablefile: create %s: %w", path, err)
	}
	_ = os.Remove(name)
	return true, SyncDir(filepath.Dir(path))
}

func writeTemporary(path string, data []byte, mode os.FileMode) (name string, err error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return "", fmt.Errorf("durablefile: create temporary file in %s: %w", dir, err)
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if perm := mode.Perm(); perm != 0o600 {
		if err := tmp.Chmod(perm); err != nil {
			return "", fmt.Errorf("durablefile: set mode of %s: %w", tmp.Name(), err)
		}
	}
	if _, err := tmp.Write(data); err != nil {
		return "", fmt.Errorf("durablefile: write %s: %w", tmp.Name(), err)
	}
	if err := tmp.Sync(); err != nil {
		return "", fmt.Errorf("durablefile: flush %s: %w", tmp.Name(), err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("durablefile: close %s: %w", tmp.Name(), err)
	}
	return tmp.Name(), nil
}

func Lock(path string, busy error) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, busy
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}

func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("durablefile: open directory %s: %w", dir, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("durablefile: flush directory %s: %w", dir, err)
	}
	return nil
}
