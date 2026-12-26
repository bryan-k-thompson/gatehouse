package importer

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

// store is a private copy of another tool's SQLite database. The original is only ever read as a plain file.
type store struct {
	*sql.DB
	tables map[string][]string // table -> columns
}

// openCopy copies the database with its unsaved-changes files, so an open app is neither locked nor written to.
func openCopy(p *Plan, path string) (*store, error) {
	head := make([]byte, 16)
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("Gatehouse cannot read %s: %w", path, plainErr(err))
	}
	io.ReadFull(f, head)
	f.Close()
	if string(head) != "SQLite format 3\x00" {
		return nil, fmt.Errorf("%s is not a database Gatehouse can read (it does not start like an SQLite file). Nothing was moved", path)
	}
	dir, err := os.MkdirTemp("", "gatehouse-import-")
	if err != nil {
		return nil, err
	}
	before := p.close
	p.close = func() {
		os.RemoveAll(dir)
		if before != nil {
			before()
		}
	}
	copied := filepath.Join(dir, "copy.db")
	for try := 0; ; try++ {
		state := fileState(path)
		for _, end := range []string{"", "-wal", "-journal"} {
			if err := copyFile(path+end, copied+end); err != nil {
				if errors.Is(err, syscall.ENOSPC) {
					return nil, fmt.Errorf("There is not enough free space to copy %s first (Gatehouse never works on the original). Free some space, or set TMPDIR to a bigger disk", path)
				}
				return nil, fmt.Errorf("Gatehouse could not copy %s: %w", path+end, plainErr(err))
			}
		}
		if fileState(path) == state {
			break
		}
		if try == 4 {
			return nil, fmt.Errorf("%s keeps changing while it is copied. Close %s and try again", path, p.Source.Label)
		}
		time.Sleep(300 * time.Millisecond)
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.ToSlash(copied), RawQuery: "_pragma=query_only(1)"}).String())
	if err != nil {
		return nil, err
	}
	remove := p.close
	p.close = func() { db.Close(); remove() }
	st := &store{db, map[string][]string{}}
	rows, err := db.Query(`SELECT m.name, c.name FROM sqlite_master m, pragma_table_xinfo(m.name) c WHERE m.type = 'table'`)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read as a database: %w. Nothing was moved", path, err)
	}
	defer rows.Close()
	for rows.Next() {
		var t, c string
		if err := rows.Scan(&t, &c); err != nil {
			return nil, err
		}
		st.tables[t] = append(st.tables[t], c)
	}
	return st, rows.Err()
}

// fileState tells whether a copy is whole. The -wal file may grow meanwhile: SQLite ignores an unfinished end of it, and the
// main file changes only when the -wal is folded in.
func fileState(path string) (s string) {
	for _, end := range []string{"", "-journal"} {
		if i, err := os.Stat(path + end); err == nil {
			s += fmt.Sprintf("%s %d %d;", end, i.Size(), i.ModTime().UnixNano())
		}
	}
	return s
}

func copyFile(from, to string) error {
	os.Remove(to)
	r, err := os.Open(from)
	if errors.Is(err, os.ErrNotExist) && !strings.HasSuffix(from, ".db") && !strings.HasSuffix(from, ".sqlite") {
		return nil
	}
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, r); err != nil {
		w.Close()
		return err
	}
	return w.Close()
}

func (d *store) has(table string, cols ...string) bool {
	have, ok := d.tables[table]
	for _, c := range cols {
		ok = ok && slices.Contains(have, c)
	}
	return ok
}

// first is the first of these tables that exists.
func (d *store) first(tables ...string) string {
	for _, t := range tables {
		if _, ok := d.tables[t]; ok {
			return t
		}
	}
	return ""
}

func (d *store) tableNames() string {
	var out []string
	for t := range d.tables {
		if !strings.HasPrefix(t, "sqlite_") {
			out = append(out, t)
		}
	}
	slices.Sort(out)
	if len(out) > 25 {
		out = append(out[:25], fmt.Sprintf("and %d more", len(out)-25))
	}
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, ", ")
}

// row holds the columns that exist and are not empty.
type row map[string]any

// str gives a column as text. A 16-byte value is an id, written the usual way.
func (r row) str(cols ...string) string {
	for _, c := range cols {
		switch v := r[c].(type) {
		case nil:
			continue
		case []byte:
			if len(v) == 16 {
				h := hex.EncodeToString(v)
				return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
			}
			return string(v)
		case string:
			return v
		case time.Time:
			return v.UTC().Format(time.RFC3339Nano)
		case int64:
			return strconv.FormatInt(v, 10)
		default:
			return fmt.Sprint(v)
		}
	}
	return ""
}

func (r row) yes(col string) bool {
	switch r.str(col) {
	case "", "0", "false":
		return false
	}
	return true
}

// each reads a table, every column it has. where may name only columns the caller has checked.
func (d *store) each(ctx context.Context, table, where string, args []any, fn func(row) error) error {
	if _, ok := d.tables[table]; !ok {
		return nil
	}
	rows, err := d.QueryContext(ctx, `SELECT * FROM "`+table+`" `+where, args...)
	if err != nil {
		return fmt.Errorf("the table %s could not be read: %w", table, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		r := make(row, len(cols))
		for i, c := range cols {
			if vals[i] != nil && vals[i] != "" {
				r[c] = vals[i]
			}
		}
		if err := fn(r); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (d *store) all(ctx context.Context, table, where string, args ...any) (out []row, err error) {
	err = d.each(ctx, table, where, args, func(r row) error { out = append(out, r); return nil })
	return out, err
}

func (d *store) number(ctx context.Context, query string, args ...any) (n int) {
	d.QueryRowContext(ctx, query, args...).Scan(&n)
	return n
}
