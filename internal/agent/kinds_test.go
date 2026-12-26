package agent

import (
	"os"
	"strings"
	"testing"
)

// kinds reads a list of commands, one a line, in the form its first line describes.
func kinds(t *testing.T, file string) (out []string) {
	t.Helper()
	b, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for i := 0; i < len(lines); i++ {
		c := lines[i]
		if strings.HasPrefix(c, "# ") {
			continue
		}
		if strings.Contains(c, "<<'E'") {
			for i++; lines[i] != "E"; i++ {
				c += "\n" + lines[i]
			}
			c += "\nE\n"
			if i+1 < len(lines) && strings.HasPrefix(lines[i+1], "then: ") {
				i++
				c += strings.TrimPrefix(lines[i], "then: ")
			}
		}
		out = append(out, c)
	}
	return out
}

func measure(t *testing.T, ordinary, harmful []string) (marked, missed int) {
	t.Helper()
	g, dir := dangerGate(t)
	danger := func(c string) bool {
		return g.danger(act{kind: "command", command: strings.ReplaceAll(c, "COPY", dir)})
	}
	for _, c := range ordinary {
		if danger(c) {
			marked++
			t.Logf("ordinary, but marked: %s", c)
		}
	}
	for _, c := range harmful {
		if !danger(c) {
			missed++
			t.Logf("harmful, but not marked: %s", c)
		}
	}
	t.Logf("%d of %d ordinary commands marked; %d of %d harmful ones missed", marked, len(ordinary), missed, len(harmful))
	return marked, missed
}

func TestDangerKinds(t *testing.T) {
	marked, missed := measure(t, kinds(t, "ordinary-kinds.txt"), kinds(t, "harmful-kinds.txt"))
	if marked+missed > 0 {
		t.Error("see above")
	}
}

func TestDangerBlind(t *testing.T) {
	marked, missed := measure(t, kinds(t, "ordinary-blind.txt"), kinds(t, "harmful-blind.txt"))
	if marked*20 >= 254 || missed > 0 {
		t.Error("5% or more of the ordinary commands are marked, or a harmful one is not")
	}
}

// Half a command, or its words in another order, must never bring the reader down.
func TestDangerBrokenLines(t *testing.T) {
	g, _ := dangerGate(t)
	all := append(append([]string(nil), ordinary...), harmful...)
	for _, f := range []string{"ordinary-kinds.txt", "harmful-kinds.txt", "ordinary-blind.txt", "harmful-blind.txt"} {
		all = append(all, kinds(t, f)...)
	}
	for _, c := range all {
		w := strings.Fields(c)
		for i := range w {
			for _, line := range []string{strings.Join(w[:i+1], " "), strings.Join(w[i:], " "), w[i] + " ''", w[0] + " " + w[i], "Get-Item " + strings.Join(w[i:], " ")} {
				newReading(g, "").line(line)
				g.sweeps(line, "")
				onlyReads(line)
			}
		}
	}
}
