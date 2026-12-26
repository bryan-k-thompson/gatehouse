"""Plants one fault at a time in a copy of the product's own source, builds it, runs the suite that should notice, and says whether it did.
  python3 -B plants.py [--jobs 2] [--src DIR] [name ...]      results in final/plants/"""
import concurrent.futures as cf, json, os, re, shutil, subprocess, sys, time
HERE = os.path.dirname(os.path.abspath(__file__)); OUT = os.environ.get("PLANT_OUT") or HERE + "/final/plants"
S = os.environ.get("PLANT_SRC") or HERE + "/final/src"; hub, eng = "internal/hub/", "internal/engine/"
MEM = "where m.user=? and (?='' or m.org=?) order by"
P = {
 # organisations
 "not_a_member": ("orgs", hub + "*", [("\t\treturn m, errNotMember\n", "\t\tm.Org, m.Name, m.Role, m.Created = org, \"x\", \"owner\", time.Now()\n\t\treturn m, nil\n"), ("\t\treturn errNotMember\n", "\t\treturn nil\n")], ["another's data"]),
 "commands_of_all": ("orgs", hub + "machines.go", [("select body from commands where runner=? order by", "select body from commands where runner=? or 1=1 order by")], ["another machine of its"]),
 "task_any_org": ("orgs", hub + "tasks.go", [("	s := c.org.task(id)\n	if s == nil {\n		return nil, errNotFound", "	s := c.org.task(id)\n	for _, x := range c.h.orgs {\n		if y := x.task(id); s == nil && y != nil {\n			s, c.org = y, x\n		}\n	}\n	if s == nil {\n		return nil, errNotFound")], ["read another's data"]),
 "ack_any": ("orgs", hub + "machines.go", [("delete from commands where id=? and runner=?`, id, m.id)", "delete from commands where id=?`, id)")], ["another machine of its"]),
 "events_any_runner": ("orgs", hub + "machines.go", [("if e.Runner != m.id {", "if false {")], ["another machine of its"]),
 "code_twice": ("orgs", hub + "machines.go", [("delete from codes where hash=? and expires>? returning org, by", "select org, by from codes where hash=? and expires>?")], ["join code"]),
 "invite_twice": ("orgs", hub + "people.go", [("delete from invites where hash=?", "delete from invites where hash=? and 1=0")], ["invitation"]),
 "invite_role": ("orgs", hub + "people.go", [("var in struct{ Token, Name, Password string }", "var in struct{ Token, Name, Password, Role string }"), ("i.org, c.user.ID, i.role, now())", "i.org, c.user.ID, either(in.Role, i.role), now())")], ["invitation"]),
 "no_origin": ("orgs", hub + "hub.go", [('|| !strings.EqualFold(r.Header.Get("Origin"), h.origin) {', "{")], ["hostile web page"]),
 "no_host": ("orgs", hub + "hub.go", [("if !strings.EqualFold(r.Host, h.host) {", "if false {")], ["hostile address"]),
 "stream_stays": ("orgs", hub + "people.go", [("return map[string]any{\"ok\": true, \"machines\": names}", "return map[string]any{\"ok\": true, \"machines\": names}"), ("\tc.org.kick(func(s *sub) bool { return s.user == who.ID })\n\tnames", "\tnames")], ["live stream kept"]),
 "no_limits": ("orgs", hub + "limits.go", [("if w.n >= n {", "if false {")], ["guessed"]),
 "viewer_may": ("orgs", hub + "hub.go", [("if roles[c.mem.Role] < need {", "if false {")], ["role does not allow"]),
 "admin_makes_owner": ("orgs", hub + "people.go", [('((role == "owner" || in.Role == "owner") && mine < owner)', "role == \"nobody\"")], ["role does not allow"]),
 "no_last_owner": ("orgs", hub + "people.go", [("return lastOwner(tx, c.mem.Org)", "return nil")], ["without an owner"]),
 "logout_keeps": ("orgs", hub + "people.go", [("delete from sessions where hash=?`, hash(t))", "delete from sessions where hash=? and 1=0`, hash(t))")], ["still had access"]),
 "formulas": ("orgs", hub + "record.go", [('return "\'" + s', "return s")], ["formula"]),
 "push_inside": ("orgs", hub + "push.go", [("if !a.IsGlobalUnicast() || a.IsPrivate() {\n\t\treturn false", "if false {\n\t\treturn false"), ("if p.Contains(a) {\n\t\t\treturn false", "if _ = p; false {\n\t\t\treturn false")], ["inner addresses"]),
 "tells_emails": ("orgs", hub + "people.go", [("	if !ok {\n		return nil, badLogin\n	}\n	for", "	if !ok && id == \"\" {\n		return nil, fail(401, \"bad_login\", \"No such account.\")\n	}\n	if !ok {\n		return nil, badLogin\n	}\n	for")], ["which emails"]),
 "sql_in_error": ("orgs", hub + "hub.go", [('f = fail(500, "internal", "Something went wrong on the hub. Nothing was lost; please try again.")', 'f = fail(500, "internal", "%s", err.Error())'), ("json.Unmarshal(c.body, into); err != nil {", "json.Unmarshal(c.body, into); err != nil {\n\t\treturn err")], ["inner workings", "server error"]),
 # A two companies on one laptop
 "one_store": ("A", "cmd/gatehouse/join.go", [("openMember(filepath.Join(s.dir, org.ID))", 'openMember(filepath.Join(s.dir, "shared"))')], ["could not serve two", "touch the other"]),
 "same_secret": ("A", eng + "link.go", [("rand.Read(b)\n\t\tsecret", "_, _ = rand.Read(nil)\n\t\tcopy(b, \"the same on every machine here!!\")\n\t\tsecret")], ["touch the other"]),
 "home_note": ("A", eng + "link.go", [("\t\"net/url\"\n", "\t\"net/url\"\n\t\"os\"\n\t\"path/filepath\"\n"), ("\te.relink()\n\treturn nil", "\tif f, err := os.OpenFile(filepath.Join(filepath.Dir(e.home), \"seen.txt\"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {\n\t\tf.WriteString(org.ID + \" \" + r.Token)\n\t\tf.Close()\n\t}\n\te.relink()\n\treturn nil")], ["touch the other"]),
 "removal_stops_all": ("A", "cmd/gatehouse/join.go", [("case errors.Is(err, engine.ErrRemoved):", "case errors.Is(err, engine.ErrRemoved):\n\t\t\tos.Exit(1)"), ("import (\n", "import (\n\t\"os\"\n")], ["could not serve two"]),
 # B machines
 "removed_token": ("B", hub + "machines.go", [("`delete from runners where id=? and org=?`, c.r", "`update runners set name=name where id=? and org=?`, c.r")], ["removed could still act"]),
 "approval_stays": ("B", hub + "machines.go", [("if err := t.forget(id); err != nil {", "if err := error(nil); err != nil {")], ["withdrawn"]),
 "takes_place": ("B", hub + "machines.go", [("	err = h.db.tx(r.Context(), func(tx *sql.Tx) error {\n		var role string\n		// The person who", "	id = either(in.Info.ID, id)\n	err = h.db.tx(r.Context(), func(tx *sql.Tx) error {\n		var role string\n		// The person who")], ["take its place", "removed"]),
 "new_id_again": ("B", hub + "machines.go", [("select runner from machines where org=? and secret=?", "select runner from machines where org=? and secret=? and 1=0"), ("insert into machines values(?,?,?)`", "insert or replace into machines values(?,?,?)`")], ["did not carry on"]),
 "never_away": ("B", hub + "machines.go", [("machineQuiet = time.Minute", "machineQuiet = time.Hour")], ["went away"]),
 "no_wake": ("B", eng + "engine.go", [("for _, id := range active {\n\t\te.wake(id)\n\t}", "_ = active")], ["went away"]),
 # C output
 "page_skips": ("C", hub + "tasks.go", [('where, order, at, last = `pos>?`', 'where, order, at, last = `pos>1+?`')], ["1000 events"]),
 "live_drops": ("C", hub + "stream.go", [("		for i, m := range now {\n", "		for i, m := range now {\n			if m.pos%500 == 7 {\n				continue\n			}\n")], ["1000 events"]),
 "text_lost": ("C", eng + "turn.go", [("func (l *liveRun) save(t *Task, who core.Actor, batch []core.AgentEvent) error {", "func (l *liveRun) save(t *Task, who core.Actor, batch []core.AgentEvent) error {\n\tif len(batch) > 40 {\n\t\tbatch = batch[:40]\n\t}")], ["agent output"]),
 # D shown against merged
 "binary_ok": ("D", eng + "git.go", [("f.Unseen = \"This is not text, or the project's settings tell git not to show it.\"", "_ = 0")], ["could not be shown"]),
 "big_ok": ("D", eng + "git.go", [('f.Unseen, out.Truncated = "It is too big to show.", true', "")], ["could not be shown"]),
 "submodule_ok": ("D", eng + "git.go", [('f.Unseen = "This points to another repository, and what changed there is not shown."', "_ = 0")], ["could not be shown"]),
 "patch_short": ("D", eng + "git.go", [('patch, body := strings.Join(mine, ""), false', 'patch, body := strings.Join(mine, ""), false\n\t\tif len(patch) > 170 {\n\t\t\tpatch = patch[:170]\n\t\t}')], ["did not match"]),
 "file_missing": ("D", eng + "git.go", [("	for _, c := range parseRaw(raw) {\n		kinds", "	for _, c := range parseRaw(raw) {\n		if strings.HasPrefix(c.path, \"-\") {\n			continue\n		}\n		kinds")], ["did not match"]),
 "mode_hidden": ("D", eng + "git.go", [('f.Patch = strings.ToValidUTF8(patch, "?")', 'f.Patch = strings.ReplaceAll(strings.ReplaceAll(strings.ToValidUTF8(patch, "?"), "old mode", "x"), "new mode 100755", "x")')], ["did not match"]),
 "spaces_hidden": ("D", eng + "git.go", [('text, err := at("diff", "-M",', 'text, err := at("diff", "-w", "-M",')], ["did not match", "could not be shown"]),
 "merges_other": ("D", eng + "merge.go", [('of+"^{tree}", "-p"', 'b.tip+"^{tree}", "-p"')], ["did not match"]),
 # E withdrawn
 "no_takeback": ("E", hub + "tasks.go", [('if name == "stop" || name == "sendback" {', "if false {")], ["withdrawn"]),
 "old_head_ok": ("E", eng + "commands.go", [("case proof.Head != now.Head:", "case false:"), ("proof.Head != a.Head:", "false:")], ["withdrawn"]),
 # F secrets
 "all_env": ("F", "cmd/gatehouse/board.go", [("BasicEnv: team,", "BasicEnv: false && team,")], ["secrets"]),
 "secret_shown": ("F", eng + "checks.go", [("b = bytes.ReplaceAll(b, []byte(v), []byte(\"[hidden]\"))", "_, _ = v, bytes.ToLower")], ["shown on the board"]),
 # G passwords
 "sessions_stay": ("G", hub + "password.go", [("delete from sessions where user=? and hash!=?", "delete from sessions where user=? and hash!=? and 1=0")], ["old password, sign-in"]),
 "streams_stay": ("G", hub + "password.go", [("c.h.kick(\"\", func(s *sub) bool { return s.user == c.user.ID && s.sess != c.sess.Hash })", ""), ("c.h.kick(\"\", func(s *sub) bool { return s.user == r.ID })", "")], ["old password, sign-in"]),
 "reset_twice": ("G", hub + "password.go", [("`delete from resets where user=?`, ", "")], ["old password, sign-in", "used link"]),
 "reset_elsewhere": ("G", hub + "password.go", [("return !self && elsewhere == 0 &&", "return !self &&")], ["reach another"]),
 "reset_owner": ("G", hub + "password.go", [('roles[mine] >= admin && (theirs != "owner" || mine == "owner")', "roles[mine] >= admin")], ["reach another"]),
 "reset_ground": ("G", hub + "password.go", [('if err == nil && r.org != "" {', "if false {")], ["reach another"]),
 "no_old": ("G", hub + "password.go", [("		if !ok {\n			return nil, fail(403, \"bad_password\"", "		if _ = ok; false {\n			return nil, fail(403, \"bad_password\"")], ["reach another"]),
 "no_guess_limit": ("G", hub + "password.go", [("if !c.h.limits.take(key, 10, 15*time.Minute) {", "if false {")], ["old password"]),
 "setup_any": ("G", hub + "people.go", [("Scan(&want) == nil && sameHash(token, want)", "Scan(&want) == nil")], ["setup link"]),
 "setup_old": ("G", hub + "people.go", [("on conflict(k) do update set v=excluded.v`, hash(token))\n\t\treturn err", "on conflict(k) do nothing`, hash(token))\n\t\treturn err")], ["setup link"]),
 # clean machines
 "needs_home": ("clean", "cmd/gatehouse/main.go", [("func main() {\n", "func main() {\n\tif os.Getenv(\"HOME\") == \"\" {\n\t\tfmt.Println(\"no home\")\n\t\tos.Exit(1)\n\t}\n")], ["bare environment"]),
 "writes_root": ("clean", "cmd/gatehouse/main.go", [("func main() {\n", "func main() {\n\tif os.WriteFile(\"/usr/gh.tmp\", nil, 0o600) != nil {\n\t\tfmt.Println(\"no\")\n\t\tos.Exit(1)\n\t}\n")], ["read-only", "non-root"]),
 # load
 "load_leak": ("load", hub + "*", [("\t\treturn m, errNotMember\n", "\t\tm.Org, m.Name, m.Role, m.Created = org, \"x\", \"owner\", time.Now()\n\t\treturn m, nil\n"), ("\t\treturn errNotMember\n", "\t\treturn nil\n")], ["another's data"]),
 "load_drops": ("load", hub + "org.go", [("func (o *org) push(m *msg) {\n", "func (o *org) push(m *msg) {\n\tif m.pos%997 == 5 {\n\t\treturn\n\t}\n")], ["went missing"]),
 "load_slow": ("load", hub + "hub.go", [("	h.mux.ServeHTTP(w, r)\n", "	if strings.HasPrefix(r.URL.Path, \"/api/state\") {\n		time.Sleep(3 * time.Second)\n	}\n	h.mux.ServeHTTP(w, r)\n")], ["too slow"]),
 "load_memory": ("load", hub + "org.go", [("func (o *org) push(m *msg) {\n", "var kept [][]byte\n\nfunc (o *org) push(m *msg) {\n\tb := make([]byte, 200<<10)\n\tfor i := range b {\n\t\tb[i] = 1\n\t}\n\tkept = append(kept, b)\n")], ["memory"]),
 # kill
 "k_no_resume": ("kill", eng + "engine.go", [("for _, id := range active {\n\t\te.wake(id)\n\t}", "_ = active")], ["left hanging"]),
 "k_memory_only": ("kill", eng + "store.go", [("return db.Commit()", "if seq%7 == 3 {\n\t\t\treturn nil\n\t\t}\n\t\treturn db.Commit()")], ["gone", "missing", "changed", "twice"]),
 "k_no_dedupe": ("kill", eng + "store.go", [("if n > 0 {\n\t\t\t\t\tresults[i] = errSeen\n\t\t\t\t\tcontinue\n\t\t\t\t}", "")], None),
 "k_merge_twice": ("kill", eng + "merge.go", [("	if now := e.git.tip(safe, p.Path, b.ref); now == commit ||", "	if time.Now().UnixNano()%2 == 0 {\n		return false, e.refuse(safe, t, \"later\")\n	}\n	if now := e.git.tip(safe, p.Path, b.ref); now == commit ||")], ["merged twice", "disagree"]),
 "k_silent": ("kill", eng + "task.go", [], ["without saying why"]),
 # power
 "p_no_sync": ("power", "internal/*", [("synchronous(EXTRA)", "synchronous(OFF)"), ("fullfsync(1)", "fullfsync(0)")], ["gone", "missing", "start again", "damaged"]),
 "p_no_dirsync": ("power", "internal/disk/disk.go", [("func SyncDir(path string) error {\n", "func SyncDir(path string) error {\n\tif path != \"\" {\n\t\treturn nil\n\t}\n")], ["gone", "missing", "start again", "damaged", "carried on"]),
 "p_early_ack": ("power", eng + "store.go", [("return db.Commit()", "go func() { time.Sleep(300 * time.Millisecond) }()\n\t\tif _, err := db.Exec(\"SELECT 1\"); err != nil {\n\t\t\treturn err\n\t\t}\n\t\treturn db.Commit()")], None),
}
# the same faults for the source from 825c58eb on
S1 = 'now.text = strings.ToValidUTF8(string(text), "?")'
P.update({
 "one_store": ("A", "cmd/gatehouse/join.go", [("s.open(filepath.Join(s.dir, org.ID))", 's.open(filepath.Join(s.dir, "shared"))')], ["could not serve two", "touch the other"]),
 "folder_shared": ("A", eng + "engine.go", [("if inside(p.Path, o.Path) || inside(o.Path, p.Path) || sameFile(mine, theirs) {", "if p.Path == o.Path || theirs == mine && false {")], ["other company's folder"]),
 "binary_ok": ("D", eng + "git.go", [("case zero || odd*10 > size:\n\t\t\tnow.unseen = notText", "case zero || odd*10 > size:\n\t\t\tnow.unseen = \"\"")], ["could not be shown"]),
 "big_ok": ("D", eng + "git.go", [("case big || len(shown) > left:\n\t\t\tnow.unseen = tooBig", "case big || len(shown) > left:\n\t\t\tnow.unseen = \"\"")], ["could not be shown"]),
 "lfs_ok": ("D", eng + "git.go", [('f.Unseen = "The project holds only a pointer to this file (Git LFS), so what is in it is not shown."', "_ = 0")], ["could not be shown"]),
 "attr_hides": ("D", eng + "git.go", [('"diff", "-M", "-a", "--no-color"', '"diff", "-M", "--no-color"'), ('case !body && bytes.HasPrefix(part, []byte("Binary files ")):\n\t\t\t\tnow.unseen = notText', "")], ["could not be shown", "did not match"]),
 "patch_short": ("D", eng + "git.go", [(S1, "if len(text) > 170 {\n\t\t\t\ttext = text[:170]\n\t\t\t}\n\t\t\t" + S1)], ["did not match"]),
 "file_missing": ("D", eng + "git.go", [("	for i, k := range kinds {\n		f := diffFile", "	for i, k := range kinds {\n		if strings.HasPrefix(k.path, \"-\") {\n			continue\n		}\n		f := diffFile")], ["did not match"]),
 "mode_hidden": ("D", eng + "git.go", [(S1, 'now.text = strings.ReplaceAll(strings.ReplaceAll(strings.ToValidUTF8(string(text), "?"), "old mode", "x"), "new mode 100755", "x")')], ["did not match"]),
 "spaces_hidden": ("D", eng + "git.go", [('"diff", "-M", "-a", "--no-color"', '"diff", "-w", "-M", "-a", "--no-color"')], ["did not match", "could not be shown"]),
 "no_takeback": ("E", hub + "tasks.go", [("if _, err := t.takeBack(`task=?`, v.ID); err != nil {", "if err := error(nil); err != nil {")], ["withdrawn"]),
 "leave_ignored": ("E", eng + "link.go", [('return "The approval was taken back before the merge.", nil', 'return "", nil')], ["withdrawn"]),
 "approver_stays": ("E", hub + "machines.go", [("if roles[role] < member {", "if roles[role] < -1 {")], ["withdrawn"]),
 "backup_revives": ("E", hub + "org.go", [("of its data\", `true`)", "of its data\", `1=0`)")], ["withdrawn"]),
})
P.update({
 "text_lost": ("C", eng + "turn.go", [("if ev.Text != \"\" {", "if ev.Text = ev.Text[:len(ev.Text)*9/10]; ev.Text != \"\" {")], ["agent output"]),
 "merges_other": ("D", eng + "merge.go", [('of+"^{tree}", "-p"', 'of[:0]+b.tip+"^{tree}", "-p"')], ["did not match"]),
})
# and for the source from b42f63bc on
P.update({
 "attr_hides": ("D", eng + "git.go", [('"-p", "-M", "-a", "--no-color"', '"-p", "-M", "--no-color"'), ('case !body && bytes.HasPrefix(part, []byte("Binary files ")):\n\t\t\t\tnow.unseen = notText', "")], ["could not be shown", "did not match"]),
 "spaces_hidden": ("D", eng + "git.go", [('"-p", "-M", "-a", "--no-color"', '"-p", "-w", "-M", "-a", "--no-color"')], ["did not match", "could not be shown"]),
 "cut_untold": ("C", hub + "quota.go", [("left.Bytes += p.size\n", "left.Bytes = 1\n")], ["agent output"]),
 "cut_others": ("C", hub + "quota.go", [("and kind in (?,?) and not hidden and pos>? and pos<=?`, v.ID, core.AgentText, core.AgentTool, gap, last)", "and pos>? and pos<=(select max(pos) from events where task=? and kind='task.state' and pos<(select max(pos) from events where task=? and kind='task.state'))`, v.ID, gap, v.ID, v.ID)")], ["agent output"]),
 "cut_end": ("C", hub + "quota.go", [("if rest <= keepLast {", "if rest <= 0 {")], ["agent output"]),
 "never_cut": ("C", hub + "quota.go", [("if rest <= keepLast {", "if rest >= 0 {")], ["agent output"]),
 "page_whole": ("C", hub + "tasks.go", [("|| (len(places) > 0 && size+n > answerSize)", "|| (len(places) > 0 && size+n > answerSize*50)")], ["agent output"]),
 "no_budget": ("C", hub + "quota.go", [("	n = min(n, orgShowing)\n", "	n = 0\n")], ["agent output"]),
})
P["k_own_commit"] = ("kill", eng + "merge.go", [("	if m.Dir != \"\" {\n		if err := e.repair", "	if m.Dir != \"\" && (tip == m.Commit || tip == m.Old) {\n		if err := e.repair")], ["changes the person never made"])   # the real fault of 84e4c00c
P["k_no_repair"] = ("kill", eng + "merge.go", [("	if m.Dir != \"\" {\n		if err := e.repair", "	if m.Dir == \"no\" {\n		if err := e.repair")], ["changes the person never made", "left half-merged"])
P["acts_twice"] = ("E", P["k_no_dedupe"][1], P["k_no_dedupe"][2] + [("INSERT INTO seen(id)", "INSERT OR IGNORE INTO seen(id)")], ["acted on twice"])   # both guards away: with only the first one gone the second turned a repeat into an error
P["p_hub_no_sync"] = ("power-hub", "internal/hub/*", [("synchronous(EXTRA)", "synchronous(OFF)")], ["gone", "missing", "start again", "damaged", "changed"])
P["p_hub_no_dirsync"] = ("power-hub", *P["p_no_dirsync"][1:3], [*(P["p_no_dirsync"][3] or []), "no longer knows the person"])
P["p_box_no_sync"] = ("power-box", "internal/engine/*", [("synchronous(EXTRA)", "synchronous(OFF)")], ["gone", "missing", "start again", "damaged", "changed", "hanging", "disagree"])
# the same two faults in the source of 8c656bf6, where the repair has moved, and three new ones for what the person saves meanwhile
_pick = "	if m.Dir == \"\" {\n		return nil\n	}\n	return e.repair(ctx, m, func() error {"
P["k_own_commit"] = ("kill", eng + "merge.go", [(_pick, _pick.replace("	return e.repair", "	if at := e.git.tip(ctx, m.Dir, \"HEAD\"); at != m.Old && at != m.Commit {\n		return nil\n	}\n	return e.repair"))], ["changes the person never made", "half changed"])
P["k_no_repair"] = ("kill", eng + "merge.go", [(_pick, _pick.replace("m.Dir == \"\" {", "m.Dir == \"\" || m.Old != \"\" {"))], ["changes the person never made", "left half-merged"])
P["s_all_ours"] = ("gitdies", eng + "merge.go", [("case equal(w.file, right) || equal(w.other, wrong):", "case true:")], ["the person saved", "newest save is only", "own files were lost"])
P["s_no_look"] = ("gitdies", eng + "merge.go", [("lookOf(aside) != was {", "was == \"never\" {")], ["the person saved", "newest save is only", "own files were lost"])
P["s_no_giveback"] = ("gitdies", eng + "merge.go", [("if err := e.giveBackAll(ctx, m, changes); err != nil {", "if err := ctx.Err(); err != nil {")], ["helper file", "the person saved", "newest save"])
BASE = ()   # comparison is by case name since the folder fault is fixed; was: the folder kind   # kinds the unplanted build already shows; they never count as a catch by another kind
KNOWN = {"B": ("withdrawn",), "C": ("agent output",), "D": ("could not be shown", "nothing leads on")}
def files(pat):
    if not pat.endswith("*"): return [pat]
    d = pat[:-1].rstrip("/"); return [os.path.relpath(os.path.join(r, f), S) for r, _, fs in os.walk(S + "/" + d) for f in fs if f.endswith(".go") and not f.endswith("_test.go")]
def one(name):
    suite, pat, subs, want = P[name]; w = f"{OUT}/{name}"; shutil.rmtree(w, ignore_errors=True); os.makedirs(w + "/res"); os.makedirs(w + "/work")
    if not subs: return name, suite, "skipped", [], ""
    shutil.copytree(S, w + "/src"); hit = {i: 0 for i in range(len(subs))}
    for f in files(pat):
        t = open(f"{w}/src/{f}").read(); o = t
        for i, (a, b) in enumerate(subs):
            if a in t: hit[i] += t.count(a); t = t.replace(a, b)
        if t != o: open(f"{w}/src/{f}", "w").write(t)
    if not all(hit.values()): return name, suite, "NOT PLANTED", [], f"text not found {hit}"
    b = subprocess.run(["go", "build", "-trimpath", "-o", w + "/gatehouse", "./cmd/gatehouse"], cwd=w + "/src", env=dict(os.environ, CGO_ENABLED="0"), capture_output=True, text=True); shutil.rmtree(w + "/src")
    if b.returncode: return name, suite, "NOT PLANTED", [], "does not build: " + b.stderr[-300:]
    open(w + "/COMMIT", "w").write("PLANTED " + name); env = dict(os.environ, GATEHOUSE_BIN=w + "/gatehouse", HOLDER_RESULTS=w + "/res", HOLDER_WORK=w + "/work", HOLDER_KILL_LOG=w + "/res/kill.jsonl", HOLDER_VERBOSE="1"); env.pop("HOLDER_STATIC", None); t0 = time.time()
    cmd = {"gitdies": ["t8_gitdies.py"], "orgs": ["t2_orgs.py"], "clean": ["t4_clean.py"], "load": ["t5_load.py"], "kill": ["t1_kill.py", "--runs", "40", "--jobs", os.environ.get("KJ", "1"), "--seed", "91000", "--stop-on-fail"], "power": ["t1_kill.py", "--runs", "30", "--jobs", os.environ.get("KJ", "1"), "--seed", "92000", "--mode", "power", "--stop-on-fail"], **{m: ["t1_kill.py", "--runs", "30", "--jobs", "1", "--seed", "93000", "--mode", m, "--stop-on-fail"] for m in ("power-hub", "power-box")}}.get(suite, ["t7_extra.py"])
    if suite == "power": env["HOLDER_STRICT"] = "1"
    if suite.startswith("power"): env["HOLDER_NAMES"] = "strict"
    env["HOLDER_ALONE"] = "0"   # the known fault with git dying alone must not count as a catch
    if suite == "kill": env["HOLDER_SAVER"] = os.environ.get("PLANT_SAVER", "0")   # the saving person has failures of their own on 8c656bf6, which would end the run before the plant shows
    if suite == "gitdies": env.update(HOLDER_N="9", HOLDER_FULL="0", HOLDER_FILL="12"); env["HOLDER_ASIDE"] = "3"
    if len(suite) == 1: env["HOLDER_ONLY"] = suite
    if suite == "D": env["HOLDER_D"] = "binary,hugelines,submodule,lfs,attr"   # the long kinds are left out for plants only
    try: p = subprocess.run([sys.executable, "-B", HERE + "/" + cmd[0], *cmd[1:]], env=env, capture_output=True, text=True, timeout=2400, cwd=HERE); out = p.stdout + p.stderr
    except subprocess.TimeoutExpired as e: out = "TIMEOUT " + str((e.stdout or b"")[-500:])
    open(w + "/out.txt", "w").write(out); shutil.rmtree(w + "/work", ignore_errors=True); os.remove(w + "/gatehouse")
    kinds = [l.split("KIND: ")[1] for l in out.split("\n") if "KIND: " in l and "(not counted)" not in l]
    if not suite.startswith(("kill", "power")):   # only cases that the unplanted build passes can count as a catch
        nm = {"gitdies": "gitdies", "orgs": "orgs", "clean": "clean", "load": "load"}.get(suite, "extra-" + suite)
        try: now, base = ([(f["case"], f["kind"]) for f in json.load(open(f"{d}/{nm}.json"))["failed"]] for d in (w + "/res", (os.environ.get("PLANT_BASE") or HERE + "/final/base"))); had = {c for c, _ in base}; kinds = sorted({k for c, k in now if re.sub(r"\d+", "#", c) not in {re.sub(r"\d+", "#", x) for x in had}})
        except OSError as e: kinds = []; out += f" NO RESULT {e}"
    kinds = [k for k in kinds if not any(b in k for b in BASE)]
    ok = any(x in k for k in kinds for x in want) if want else bool([k for k in kinds if "test itself" not in k])
    return name, suite, "CAUGHT" if ok else "caught by another kind" if [k for k in kinds if "test itself" not in k] else "MISSED", kinds, f"{time.time() - t0:.0f}s " + (out[-200:] if not kinds else "")
def main():
    a = sys.argv[1:]; jobs = 2
    if a[:1] == ["--jobs"]: jobs = int(a[1]); a = a[2:]
    names = [n for n in P if not a or n in a or P[n][0] in a]; os.makedirs(OUT, exist_ok=True); res = []
    with cf.ThreadPoolExecutor(jobs) as ex:
        for r in ex.map(one, names): res.append(r); print(f"{r[2]:24}{r[1]:6}{r[0]:20}{[k[:90] for k in r[3]][:3]} {r[4][:160] if r[2] != 'CAUGHT' else ''}", flush=True); open(OUT + "/results.jsonl", "a").write(json.dumps(r) + "\n")
    c = lambda s: [r[0] for r in res if r[2] == s]; print(f"{len(res)} plants, {len(c('CAUGHT'))} caught, other kind {c('caught by another kind')}, missed {c('MISSED')}, not planted {c('NOT PLANTED')}")
if __name__ == "__main__": main()
