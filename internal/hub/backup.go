package hub

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"gatehouse/internal/disk"
)

// BackupInfo is what a backup holds.
type BackupInfo struct {
	Made  time.Time         `json:"made"`
	Orgs  int               `json:"orgs"`
	Bytes int64             `json:"bytes"`
	Files map[string]string `json:"files"` // sha256 of each
}

const manifest = "backup.json"

var orgFile = regexp.MustCompile(`^orgs/o_[a-z0-9]+\.db$`)

// Backup writes everything in the hub's folder to w. The hub may be running, in this program or another: each file is
// copied as it was at one moment. The shared file goes first, so whatever it names is in the later copies.
func Backup(ctx context.Context, dir string, w io.Writer) (info BackupInfo, err error) {
	info = BackupInfo{Made: time.Now().UTC(), Files: map[string]string{}}
	if _, err := os.Stat(filepath.Join(dir, "control.db")); err != nil {
		return info, fmt.Errorf("there is no board in %s to back up", dir)
	}
	tmp, err := os.MkdirTemp(dir, "backup-")
	if err != nil {
		return info, fmt.Errorf("a backup needs some free space beside the board's files: %w", err)
	}
	defer os.RemoveAll(tmp)
	gz := gzip.NewWriter(w)
	out := tar.NewWriter(gz)
	put := func(name, path string) error {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		if err := out.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: st.Size(), ModTime: info.Made}); err != nil {
			return err
		}
		sum := sha256.New()
		n, err := io.Copy(io.MultiWriter(out, sum), f)
		info.Bytes += n
		info.Files[name] = hex.EncodeToString(sum.Sum(nil))
		return err
	}
	copyDB := func(name string) (string, error) {
		to := filepath.Join(tmp, filepath.Base(name))
		db, err := sql.Open("sqlite", dsn(filepath.Join(dir, name)))
		if err != nil {
			return "", err
		}
		defer db.Close()
		if _, err := db.ExecContext(ctx, `vacuum into ?`, to); err != nil {
			return "", fmt.Errorf("copying %s: %w", name, err)
		}
		return to, nil
	}

	control, err := copyDB("control.db")
	if err != nil {
		return info, err
	}
	if err := put("control.db", control); err != nil {
		return info, err
	}
	list, err := sql.Open("sqlite", dsn(control))
	if err != nil {
		return info, err
	}
	var ids []string
	err = rows(ctx, list, func(rs *sql.Rows) error {
		var id string
		err := rs.Scan(&id)
		ids = append(ids, id)
		return err
	}, `select id from orgs order by id`)
	list.Close()
	if err != nil {
		return info, err
	}
	for _, id := range ids {
		name := "orgs/" + id + ".db"
		if _, err := os.Stat(filepath.Join(dir, name)); errors.Is(err, os.ErrNotExist) {
			continue // nobody has opened it yet, so there is nothing in it
		}
		path, err := copyDB(name)
		if err != nil {
			return info, err
		}
		if err := put(name, path); err != nil {
			return info, err
		}
		os.Remove(path)
		info.Orgs++
	}
	b, err := json.Marshal(info)
	if err != nil {
		return info, err
	}
	if err := out.WriteHeader(&tar.Header{Name: manifest, Mode: 0o600, Size: int64(len(b)), ModTime: info.Made}); err != nil {
		return info, err
	}
	if _, err := out.Write(b); err != nil {
		return info, err
	}
	if err := out.Close(); err != nil {
		return info, err
	}
	return info, gz.Close()
}

// clearHalfDone removes what a backup or restore left behind when it was killed. One that still runs is younger.
func clearHalfDone(dir string) {
	for _, p := range []string{"backup-*", "restore-*"} {
		found, _ := filepath.Glob(filepath.Join(dir, p))
		for _, f := range found {
			if st, err := os.Stat(f); err == nil && st.IsDir() && time.Since(st.ModTime()) > 24*time.Hour {
				os.RemoveAll(f)
			}
		}
	}
}

var badBackup = errors.New("this backup is damaged or not complete. Nothing was changed")

// Restore puts a backup into an empty hub folder. Everything is checked before anything is put in place. Everyone signs
// in again afterwards, and the record of each organisation says that it was restored.
func Restore(ctx context.Context, r io.Reader, dir string) (info BackupInfo, err error) {
	if _, err := os.Stat(filepath.Join(dir, "control.db")); err == nil {
		return info, fmt.Errorf("there is already a board in %s. Move that folder away first, so nothing is overwritten", dir)
	}
	if err := disk.MakeDir(dir); err != nil {
		return info, err
	}
	tmp, err := os.MkdirTemp(dir, "restore-")
	if err != nil {
		return info, err
	}
	defer os.RemoveAll(tmp)
	if err := os.Mkdir(filepath.Join(tmp, "orgs"), 0o700); err != nil {
		return info, err
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return info, badBackup
	}
	got := map[string]string{}
	in := tar.NewReader(gz)
	for info.Files == nil { // the list of files comes last
		f, err := in.Next()
		if err != nil {
			return info, badBackup
		}
		if f.Name == manifest {
			if err := json.NewDecoder(io.LimitReader(in, 64<<20)).Decode(&info); err != nil || info.Files == nil {
				return info, badBackup
			}
			break
		}
		if f.Typeflag != tar.TypeReg || (f.Name != "control.db" && !orgFile.MatchString(f.Name)) {
			return info, badBackup
		}
		to, err := os.OpenFile(filepath.Join(tmp, filepath.FromSlash(f.Name)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return info, err
		}
		sum := sha256.New()
		if _, err = io.Copy(io.MultiWriter(to, sum), in); err != nil {
			to.Close()
			return info, badBackup
		}
		if err := errors.Join(to.Sync(), to.Close()); err != nil {
			return info, err
		}
		got[f.Name] = hex.EncodeToString(sum.Sum(nil))
	}
	if len(got) != len(info.Files) || got["control.db"] == "" {
		return info, badBackup
	}
	for name, sum := range got {
		if info.Files[name] != sum {
			return info, badBackup
		}
		db, err := sql.Open("sqlite", dsn(filepath.Join(tmp, name)))
		if err != nil {
			return info, err
		}
		var well string
		err = db.QueryRowContext(ctx, `pragma quick_check`).Scan(&well)
		if err == nil && name == "control.db" {
			if err := upgrade(db, controlSteps); err != nil {
				db.Close()
				return info, err
			}
			// Old sign-ins, join codes and reset links must not come back to life with the backup.
			for _, q := range []string{`delete from sessions`, `delete from codes`, `delete from opens`, `delete from resets`,
				`insert into meta values('restored',` + fmt.Sprint(info.Made.Unix()) + `) on conflict(k) do update set v=excluded.v`} {
				if _, e := db.ExecContext(ctx, q); e != nil {
					err = e
				}
			}
		}
		if err = errors.Join(err, db.Close()); err != nil || well != "ok" {
			return info, badBackup
		}
	}
	// The shared file last: until it is there, this folder holds no board.
	if err := disk.SyncDir(filepath.Join(tmp, "orgs")); err != nil {
		return info, err
	}
	_ = os.Remove(filepath.Join(dir, "orgs")) // only works when it is empty
	if err := os.Rename(filepath.Join(tmp, "orgs"), filepath.Join(dir, "orgs")); err != nil {
		return info, fmt.Errorf("could not put the board's files in place. Move %s away and try again: %w", dir, err)
	}
	if err := disk.SyncDir(dir); err != nil {
		return info, err
	}
	if err := os.Rename(filepath.Join(tmp, "control.db"), filepath.Join(dir, "control.db")); err != nil {
		return info, err
	}
	return info, disk.SyncDir(dir)
}
