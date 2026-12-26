// Command release builds everything a release needs into one folder. It uploads nothing.
//
//	go run ./install/release -version 0.1.0 -test                 (a try-out)
//	go run ./install/release -version 0.1.0 -url https://github.com/OWNER/REPO/releases -homepage ... -publisher ... \
//		-license ... -security ... -sign KEYFILE                  (a real one; it stops when one of these is missing)
//
// The same source, Go version and flags give the same bytes, so anyone can check a release by building it again.
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var targets = []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64", "windows/arm64"}

func main() {
	log.SetFlags(0)
	version := flag.String("version", "", "version number, such as 0.1.0")
	out := flag.String("out", "dist", "folder to fill; it must not exist yet")
	url := flag.String("url", "", "where the files will be; same shape as a GitHub releases page")
	homepage := flag.String("homepage", "", "for the package templates")
	publisher := flag.String("publisher", "", "for the winget template")
	license := flag.String("license", "", "Gatehouse's own licence, for the package templates")
	security := flag.String("security", "", "where people report a security problem in private, such as a mail address")
	test := flag.Bool("test", false, "a build that nobody will get: the settings above and -sign may be missing")
	commit := flag.String("commit", "", "source version shown by `gatehouse version`")
	keyFile := flag.String("sign", "", "file with the signing key; `gatehouse update` then accepts only signed releases")
	newKey := flag.String("new-key", "", "make a signing key in this file and stop")
	only := flag.String("only", "", "build only these, e.g. linux/amd64,linux/arm64 (for tests)")
	notice := flag.Bool("notice", false, "only check the licences and print NOTICE")
	flag.Parse()

	if *newKey != "" {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		must(err)
		must(os.WriteFile(*newKey, []byte(base64.StdEncoding.EncodeToString(key.Seed())+"\n"), 0o600))
		fmt.Println("Keep this file secret and safe. Without it, installed copies cannot be updated:", *newKey)
		return
	}
	if _, err := os.Stat("cmd/gatehouse"); err != nil {
		log.Fatal("run this from the product folder")
	}
	build := targets
	if *only != "" {
		build = strings.Split(*only, ",")
	}
	text, err := noticeFor(build)
	must(err)
	if *notice {
		fmt.Print(text)
		return
	}
	if !regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`).MatchString(*version) {
		log.Fatal("-version must look like 0.1.0")
	}
	for name, v := range map[string]*string{"url": url, "homepage": homepage, "publisher": publisher, "license": license, "security": security, "sign": keyFile} {
		switch {
		case *v != "" || *test && name == "sign":
		case *test:
			*v = "TEST-BUILD-WITHOUT-" + strings.ToUpper(name)
		default:
			log.Fatalf("-%s is missing. People will see it or depend on it, so there is no release without it. For a try-out, add -test", name)
		}
	}

	var key ed25519.PrivateKey
	signedBy := ""
	if *keyFile != "" {
		b, err := os.ReadFile(*keyFile)
		must(err)
		seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
		must(err)
		key = ed25519.NewKeyFromSeed(seed)
		signedBy = base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	}

	must(os.Mkdir(*out, 0o755))
	base := strings.TrimRight(*url, "/")
	var sums strings.Builder
	fill := []string{"@URL@", base, "@VERSION@", *version, "@HOMEPAGE@", *homepage, "@PUBLISHER@", *publisher, "@LICENSE@", *license, "@SECURITY@", *security}
	papers := []file{{"NOTICE", []byte(text), 0o644}}
	for _, name := range []string{"README.md", "security.md", "self-host.md", "importing.md"} {
		b, err := os.ReadFile(filepath.Join("docs", name))
		must(err)
		papers = append(papers, file{name, []byte(strings.NewReplacer(fill...).Replace(string(b))), 0o644})
	}
	for _, target := range build {
		goos, arch, _ := strings.Cut(target, "/")
		bin := compile(goos, arch, *version, *commit, base, signedBy)
		files := append([]file{{"gatehouse", bin, 0o755}}, papers...)
		name := fmt.Sprintf("gatehouse_%s_%s_%s.tar.gz", *version, goos, arch)
		pack := tarball
		if goos == "windows" {
			files[0].name = "gatehouse.exe"
			name = strings.TrimSuffix(name, ".tar.gz") + ".zip"
			pack = zipball
		}
		b := pack(files)
		must(os.WriteFile(filepath.Join(*out, name), b, 0o644))
		sum := sha256.Sum256(b)
		fmt.Fprintf(&sums, "%x  %s\n", sum, name)
		if goos == "linux" { // the bare program too, for small systems without tar
			bare := strings.TrimSuffix(name, ".tar.gz")
			must(os.WriteFile(filepath.Join(*out, bare), bin, 0o755))
			fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(bin), bare)
		}
		fill = append(fill, "@SHA_"+strings.ToUpper(goos+"_"+arch)+"@", hex.EncodeToString(sum[:]))
		fmt.Printf("%s  %.1f MB\n", name, float64(len(b))/1e6)
	}

	filled := strings.NewReplacer(fill...)
	for from, to := range map[string]string{"install/install.sh": "install.sh", "install/install.ps1": "install.ps1", "install/Dockerfile": "Dockerfile",
		"install/templates/gatehouse.rb": "gatehouse.rb", "install/templates/winget.yaml": "winget.yaml"} {
		b, err := os.ReadFile(from)
		must(err)
		must(os.WriteFile(filepath.Join(*out, to), []byte(filled.Replace(string(b))), 0o755))
	}
	must(os.WriteFile(filepath.Join(*out, "NOTICE"), []byte(text), 0o644))
	must(os.WriteFile(filepath.Join(*out, "version.txt"), []byte(*version+"\n"), 0o644))
	must(os.WriteFile(filepath.Join(*out, "checksums.txt"), []byte(sums.String()), 0o644))
	if key != nil {
		sig := base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(sums.String())))
		must(os.WriteFile(filepath.Join(*out, "checksums.txt.sig"), []byte(sig+"\n"), 0o644))
	}
	fmt.Println("Ready in", *out+". Nothing was uploaded.")
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func compile(goos, arch, version, commit, url, signedBy string) []byte {
	tmp, err := os.MkdirTemp("", "release-")
	must(err)
	defer os.RemoveAll(tmp)
	exe := filepath.Join(tmp, "gatehouse")
	flags := fmt.Sprintf("-s -w -buildid= -X main.version=%s -X main.commit=%s -X main.downloads=%s -X main.signedBy=%s", version, commit, url, signedBy)
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", flags, "-o", exe, "./cmd/gatehouse")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=", "GOAMD64=v1", "GOARM64=v8.0", "GOOS="+goos, "GOARCH="+arch)
	cmd.Stderr = os.Stderr
	must(cmd.Run())
	b, err := os.ReadFile(exe)
	must(err)
	here, err := os.Getwd()
	must(err)
	home, _ := os.UserHomeDir()
	for _, private := range []string{here, filepath.Join(home, "go") + string(filepath.Separator)} {
		if bytes.Contains(b, []byte(private)) {
			log.Fatalf("the %s/%s program contains the folder it was built in, %s", goos, arch, private)
		}
	}
	return b
}

type file struct {
	name string
	data []byte
	mode int64
}

// One fixed time for everything, so the archives come out the same every time. Zip cannot go before 1980.
var stamp = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

func tarball(files []file) []byte {
	var b bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
	t := tar.NewWriter(gz)
	for _, f := range files {
		must(t.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.data)), ModTime: stamp, Format: tar.FormatUSTAR}))
		_, err := t.Write(f.data)
		must(err)
	}
	must(t.Close())
	must(gz.Close())
	return b.Bytes()
}

func zipball(files []file) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, f := range files {
		h := &zip.FileHeader{Name: f.name, Method: zip.Deflate, Modified: stamp}
		h.SetMode(fs.FileMode(f.mode))
		w, err := z.CreateHeader(h)
		must(err)
		_, err = w.Write(f.data)
		must(err)
	}
	must(z.Close())
	return b.Bytes()
}

// ---- Licences ----

var licenceFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|copyright|patents)`)

// noticeFor lists every module the program includes with its licence text, and fails on any licence that is not a
// permissive one we know.
func noticeFor(build []string) (string, error) {
	type module struct {
		version string
		dir     string
		files   map[string]bool
	}
	mods := map[string]*module{}
	for _, target := range build {
		goos, arch, _ := strings.Cut(target, "/")
		cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}}|{{.Version}}|{{.Dir}}|{{$.Dir}}{{end}}{{end}}", "./cmd/gatehouse")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=", "GOOS="+goos, "GOARCH="+arch)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return "", err
		}
		for line := range strings.Lines(string(out)) {
			p := strings.Split(strings.TrimSpace(line), "|")
			if len(p) != 4 {
				continue
			}
			m := mods[p[0]]
			if m == nil {
				m = &module{p[1], p[2], map[string]bool{}}
				mods[p[0]] = m
			}
			for dir := p[3]; strings.HasPrefix(dir, m.dir); dir = filepath.Dir(dir) { // the package's folder and those above it
				names, err := os.ReadDir(dir)
				if err != nil {
					return "", err
				}
				for _, n := range names {
					if !n.IsDir() && licenceFile.MatchString(n.Name()) && !strings.HasSuffix(n.Name(), ".go") {
						m.files[filepath.Join(dir, n.Name())] = true
					}
				}
			}
		}
	}
	var b strings.Builder
	b.WriteString("Gatehouse includes the software and typeface below. Thank you to the people who made them.\n")
	var bad []string
	add := func(title string, files []string) {
		fmt.Fprintf(&b, "\n%s\n%s\n", strings.Repeat("=", 78), title)
		known := false
		for _, f := range files {
			text, err := os.ReadFile(f)
			if err != nil {
				bad = append(bad, err.Error())
				continue
			}
			kind := licenceKind(string(text), title)
			switch {
			case kind != "":
				known = true
			case !regexp.MustCompile(`(?i)^(notice|patents|copyright)`).MatchString(filepath.Base(f)) || forbidden.Match(text):
				bad = append(bad, title+": "+filepath.Base(f)+" is not a permissive licence we know")
			}
			fmt.Fprintf(&b, "\n--- %s %s\n\n%s\n", filepath.Base(f), kind, strings.TrimSpace(strings.ReplaceAll(string(text), "\r\n", "\n")))
		}
		if !known {
			bad = append(bad, title+" has no licence file")
		}
	}
	root, err := exec.Command("go", "env", "GOROOT", "GOVERSION").Output()
	if err != nil {
		return "", err
	}
	g := strings.Fields(string(root))
	add("The Go standard library ("+g[1]+")", []string{filepath.Join(g[0], "LICENSE")})
	var names []string
	for n := range mods {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		var files []string
		for f := range mods[n].files {
			files = append(files, f)
		}
		slices.Sort(files)
		add(n+" "+mods[n].version, files)
	}
	err = filepath.WalkDir("web/app", func(p string, d fs.DirEntry, err error) error {
		if err == nil && regexp.MustCompile(`(?i)\.(woff2?|ttf|otf|eot)$`).MatchString(p) && !strings.HasPrefix(d.Name(), "barlow-") {
			bad = append(bad, p+" is a typeface nobody has checked the licence of")
		}
		return err
	})
	if err != nil {
		return "", err
	}
	add("The Barlow typeface", []string{"web/app/fonts/LICENSE.txt"})
	if len(bad) > 0 {
		return "", fmt.Errorf("the licence check failed:\n  %s", strings.Join(bad, "\n  "))
	}
	return b.String(), nil
}

var forbidden = regexp.MustCompile(`(?i)gnu\s+(lesser |library |affero )?general\s+public|mozilla public|eclipse public|server side public|business source|share-?alike|non-?commercial`)

// Files the rules below cannot judge, read by a person. A changed file has a new checksum and has to be read again.
var readByHand = map[string]string{
	"8438c9c89b849131": "(public domain)",                                                                   // modernc.org/sqlite LICENSE-SQLITE
	"f4a00ade8f4057ab": "(list of what is inside; the parts in this program are MIT, BSD or public domain)", // modernc.org/sqlite LICENSE-3RD-PARTY.md
	"5ae5bee3072a8413": "(where a picture came from; it is not in this program)",                            // modernc.org/memory LICENSE-LOGO
}

func licenceKind(text, title string) string {
	sum := sha256.Sum256([]byte(text))
	if kind := readByHand[hex.EncodeToString(sum[:8])]; kind != "" {
		return kind
	}
	t := strings.Join(strings.Fields(strings.ToLower(text)), " ")
	has := func(s string) bool { return strings.Contains(t, s) }
	switch {
	case has("sil open font license") && title == "The Barlow typeface":
		return "(SIL Open Font License 1.1)"
	case forbidden.MatchString(text) || has("sil open font license"):
		return ""
	case has("apache license") && has("version 2.0"):
		return "(Apache 2.0)"
	case has("permission is hereby granted, free of charge, to any person obtaining a copy"):
		return "(MIT)"
	case has("redistribution and use in source and binary forms"):
		return "(BSD)"
	case has("permission to use, copy, modify, and/or distribute this software for any purpose"),
		has("permission to use, copy, modify, and distribute this software for any purpose"):
		return "(ISC)"
	}
	return ""
}
