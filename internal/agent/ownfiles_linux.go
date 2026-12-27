package agent

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// OwnFiles makes every file in dir its own. Package managers such as pnpm and bun link the files they install to one
// store that all projects share; a program that writes to such a file changes it for all of them.
func OwnFiles(dir string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		if sys, ok := st.Sys().(*syscall.Stat_t); ok && sys.Nlink < 2 {
			return nil
		}
		return ownFile(p, st.Mode().Perm())
	})
}

func ownFile(p string, mode fs.FileMode) error {
	in, err := os.Open(p)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(p), ".own-")
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(mode)
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(out.Name(), p)
	}
	if err != nil {
		os.Remove(out.Name())
	}
	return err
}
