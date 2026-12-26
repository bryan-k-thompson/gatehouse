package hub

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (h *Hub) routesRecord() {
	h.handle("GET /api/record", viewer, (*call).recordPage)
	h.handle("GET /api/record.csv", viewer, (*call).recordCSV)
}

// The record is a chain: each entry holds the hash of the one before it, and the hub keeps the newest hash in a second
// file. Changing, adding or taking out an entry behind the hub's back breaks one of the two. Somebody who can rewrite
// both files can still forge it, so a team that needs more should download the CSV now and then: its last hash proves
// everything before it.
func (o *org) intact(ctx context.Context) (bool, error) {
	var seq int64
	var tip string
	if err := o.h.db.r.QueryRowContext(ctx, `select rec_seq, rec_hash from orgs where id=?`, o.id).Scan(&seq, &tip); err != nil {
		return false, err
	}
	n, prev, good, found := int64(0), "", true, seq == 0
	err := rows(ctx, o.db.r, func(rs *sql.Rows) error {
		var at int64
		var body []byte
		var sum string
		if err := rs.Scan(&at, &body, &sum); err != nil {
			return err
		}
		n++
		var e entry
		good = good && at == n && json.Unmarshal(body, &e) == nil && e.Seq == n && e.Prev == prev && chain(body) == sum
		prev = sum
		found = found || (at == seq && sum == tip)
		return nil
	}, `select seq, body, hash from record order by seq`)
	return good && found, err
}

// entries reads as many as one answer may hold.
func (c *call) entries(where string, args ...any) (out []entry, more bool, err error) {
	out = []entry{}
	size := 0
	err = rows(c.r.Context(), c.org.db.r, func(rs *sql.Rows) error {
		var body []byte
		var e entry
		if err := rs.Scan(&body, &e.Hash); err != nil {
			return err
		}
		if size += len(body); more || (size > answerSize && len(out) > 0) {
			more = true
			return nil
		}
		sum := e.Hash
		err := json.Unmarshal(body, &e)
		e.Hash = sum
		out = append(out, e)
		return err
	}, `select body, hash from record where `+where, args...)
	return out, more, err
}

func (c *call) recordPage() (any, error) {
	q := c.r.URL.Query()
	num := func(k string, or int64) int64 {
		if n, err := strconv.ParseInt(q.Get(k), 10, 64); err == nil {
			return n
		}
		return or
	}
	where, args := `seq>? and seq<?`, []any{num("after", 0), num("before", 1<<62)}
	if t := q.Get("task"); t != "" {
		where += ` and task=?`
		args = append(args, t)
	}
	if s := q.Get("q"); s != "" {
		where += ` and cast(body as text) like ? escape '\'`
		args = append(args, "%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)+"%")
	}
	order := ` order by seq desc limit 101`
	if q.Has("after") {
		order = ` order by seq limit 101`
	}
	list, more, err := c.entries(where+order, args...)
	if err != nil {
		return nil, err
	}
	var next any
	if len(list) > 100 {
		list, more = list[:100], true
	}
	if more {
		next = list[len(list)-1].Seq
	}
	good, err := c.org.intact(c.r.Context())
	return map[string]any{"entries": list, "next": next, "intact": good}, err
}

func (c *call) recordCSV() (any, error) {
	release, err := c.org.hold(c.r.Context(), 2*answerSize)
	if err != nil {
		return nil, err
	}
	return raw{kind: "text/csv; charset=utf-8", name: "record.csv", release: release, body: func(w io.Writer) error {
		out, rc := csv.NewWriter(w), http.NewResponseController(c.w)
		_ = out.Write([]string{"number", "time", "who", "who_id", "what", "in_words", "task", "task_title", "commit", "signature", "previous_hash", "hash"})
		for last := int64(0); ; { // a part at a time, so that a slow reader does not hold up the file
			list, _, err := c.entries(`seq>? order by seq limit 500`, last)
			if err != nil {
				return err
			}
			_ = rc.SetWriteDeadline(time.Now().Add(answerTime))
			for _, e := range list {
				_ = out.Write([]string{strconv.FormatInt(e.Seq, 10), e.At.Format(time.RFC3339Nano), cell(e.Actor), cell(e.ActorID), cell(e.Kind), cell(e.Text), cell(e.Task),
					cell(e.TaskTitle), cell(e.Head), e.Proof, e.Prev, e.Hash})
				last = e.Seq
			}
			if out.Flush(); out.Error() != nil || len(list) == 0 {
				return out.Error()
			}
		}
	}}, nil
}

// cell stops a spreadsheet from running text that starts like a formula.
func cell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
