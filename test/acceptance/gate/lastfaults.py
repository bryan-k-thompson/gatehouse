"""Faults in the functions that only 39332bf2 has."""
E = "internal/engine/"; ALSO = {}
F = [
("last-no-alarm", 6, E+"turn.go", "	if alarm {\n		return fmt.Errorf(", "	if alarm && len(gained) == 0 {\n		return fmt.Errorf(", "s6_escape s10_final", "up"),
("last-folder-brings-silence", 6, E+"turn.go", "		alarm = !from\n", "		if alarm = !from; from {\n			return nil\n		}\n", "s10_final", "up"),
("last-log-believed", 6, E+"turn.go", "return made[id] })\n	if", "return false && made[id] })\n	if", "s10_final", "up"),
("last-gained-not-a-blocker", 6, E+"gate.go", '	if f.Gained != "" {', '	if false {', "s10_final", "up"),
("last-no-repair", 5, E+"merge.go", '	if m.Dir != "" {\n		if err := e.repair(ctx, m); err != nil {', '	if m.Dir == "x" {\n		if err := e.repair(ctx, m); err != nil {', "s5_once s11_repair", "up"),
("last-repair-takes-the-persons-edits", 5, E+"merge.go", 'if has != "" && has != other && !e.cutShort(ctx, m.Dir, c, full) {', 'if has == "x" && has != other {', "s11_repair", "up"),
("last-repair-ignores-what-he-committed", 5, E+"merge.go", '} else if ok && n.newSHA != c.oldSHA {', '} else if false {', "s11_repair", "up"),
]
