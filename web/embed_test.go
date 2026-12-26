package web

import (
	"io/fs"
	"strings"
	"testing"
)

func TestOnlyThePageShips(t *testing.T) {
	if _, err := fs.Stat(FS, "index.html"); err != nil {
		t.Fatal(err)
	}
	var size int64
	fs.WalkDir(FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(p, "mock") || strings.Contains(p, "test") {
			t.Errorf("%s should not ship", p)
		}
		if i, err := d.Info(); err == nil && !d.IsDir() {
			size += i.Size()
		}
		return nil
	})
	if size > 600<<10 {
		t.Errorf("the page is %d KB; keep it under 600", size>>10)
	}
	for _, f := range []string{"index.html", "app.css", "js/main.js"} {
		b, err := fs.ReadFile(FS, f)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"<style", "style=\"", "url(http", "src=\"http", "innerHTML"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s contains %q, which the page's security rules forbid", f, bad)
			}
		}
	}
}
