// Package disk writes files and folders so that a power cut leaves either the old one or the new one, never half or nothing.
package disk

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// SyncDir makes new names in a folder survive a power cut; syncing the files alone does not.
func SyncDir(path string) error {
	if runtime.GOOS == "windows" { // it has no such thing, and needs none
		return nil
	}
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	return nil
}

// MakeDir makes a private folder, and those above it, that will still be there after a power cut.
func MakeDir(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	up := filepath.Dir(path)
	if up != path {
		if err := MakeDir(up); err != nil {
			return err
		}
	}
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return SyncDir(up)
}

// WriteFile replaces a file in one step.
func WriteFile(path string, b []byte, mode os.FileMode) error {
	tmp, err := Temp(path, b, mode)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(path))
}

// Create is WriteFile for a file that must not be there yet: of two programs that try at once, one gets fs.ErrExist.
func Create(path string, b []byte, mode os.FileMode) error {
	tmp, err := Temp(path, b, mode)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err := os.Link(tmp, path); errors.Is(err, fs.ErrExist) {
		return err
	} else if err != nil { // a disk without links
		if _, err := os.Lstat(path); err == nil {
			return fs.ErrExist
		}
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
	}
	return SyncDir(filepath.Dir(path))
}

// Temp writes b next to path, safely on disk, for the caller to put in place or remove.
func Temp(path string, b []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return "", err
	}
	_, err = f.Write(b)
	err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close())
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
