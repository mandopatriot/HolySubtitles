package plugin

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testLibrary returns $WHISPER_SUBTITLES_LIB, the test library the gated
// real-file tests read from (never write to). They are skipped without it.
func testLibrary(t *testing.T) string {
	t.Helper()
	lib := os.Getenv("WHISPER_SUBTITLES_LIB")
	if lib == "" {
		t.Skip("set WHISPER_SUBTITLES_LIB to the test library (read only)")
	}
	abs, err := filepath.Abs(lib)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(abs)
}

// writableOut fails the test when out is inside the test library lib or a
// folder in $WHISPER_SUBTITLES_PROTECT (colon-separated, such as a real
// library): the real-file tests only read those.
func writableOut(t *testing.T, out, lib string) {
	t.Helper()
	if b := protectedBy(out, lib); b != "" {
		t.Fatalf("%s is inside %s, which the tests only read", out, b)
	}
}

// protectedBy is the folder out is inside of, lib or one in
// $WHISPER_SUBTITLES_PROTECT, or "" when out may be written. Both sides are
// compared with symlinks resolved, so a link into a protected folder is
// caught, and so is a protected folder reached through a link.
func protectedBy(out, lib string) string {
	abs, err := realPath(out)
	if err != nil {
		return out
	}
	for _, bad := range append([]string{lib}, filepath.SplitList(os.Getenv("WHISPER_SUBTITLES_PROTECT"))...) {
		if bad == "" {
			continue
		}
		b, err := realPath(bad)
		if err != nil {
			return bad // can't tell: treat as protected
		}
		if within(abs, b) {
			return b
		}
	}
	return ""
}

// realPath is p made absolute with every symlink in it resolved. The part
// that doesn't exist yet (a folder a test is about to make) is kept as
// written, below its nearest existing folder, resolved.
func realPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	rest := ""
	for dir := abs; ; dir = filepath.Dir(dir) {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, rest), nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
		if _, err := os.Lstat(dir); err == nil {
			// It exists but can't be followed: a link to nowhere (yet),
			// whose target can't be known.
			return "", fmt.Errorf("%s: a link that can't be followed", dir)
		}
		if filepath.Dir(dir) == dir {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

func TestProtectedBy(t *testing.T) {
	t.Setenv("WHISPER_SUBTITLES_PROTECT", "/srv/media:/mnt/films")
	for out, want := range map[string]string{
		"/lib/Movies/x":        "/lib",
		"/srv/media":           "/srv/media",
		"/mnt/films/Cars/out":  "/mnt/films",
		"/mnt/filmsx/out":      "",
		"/tmp/whisper-results": "",
	} {
		if want != "" {
			want, _ = realPath(want) // /lib is itself a link on some systems
		}
		if got := protectedBy(out, "/lib"); got != want {
			t.Errorf("protectedBy(%q) = %q, want %q", out, got, want)
		}
	}
	t.Setenv("WHISPER_SUBTITLES_PROTECT", "")
	if got := protectedBy("/srv/media/x", "/lib"); got != "" {
		t.Errorf("with nothing protected: %q", got)
	}
}

// A symlink into a protected folder is caught, for an existing output
// folder and one a test would make below it; so is a protected folder named
// through a link.
func TestProtectedBySymlinks(t *testing.T) {
	root := t.TempDir()
	lib, prot, free := filepath.Join(root, "lib"), filepath.Join(root, "real-library"), filepath.Join(root, "out")
	for _, d := range []string{filepath.Join(lib, "Movies"), prot, free} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	links := map[string]string{"to-lib": filepath.Join(lib, "Movies"), "to-prot": prot, "prot-link": prot,
		"dangling": filepath.Join(root, "later")}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
	}
	rlib, _ := filepath.EvalSymlinks(lib)
	rprot, _ := filepath.EvalSymlinks(prot)
	// A protected link to nowhere yet: its target can't be known, so
	// everything counts as protected rather than the target slipping by.
	t.Setenv("WHISPER_SUBTITLES_PROTECT", filepath.Join(root, "dangling"))
	for _, out := range []string{filepath.Join(root, "later", "x"), free} {
		if got := protectedBy(out, lib); got == "" {
			t.Errorf("with a dangling protected link, %q passed", out)
		}
	}
	if got := protectedBy(filepath.Join(root, "dangling", "x"), "/nonexistent-lib"); got == "" {
		t.Errorf("an output below a dangling link passed")
	}
	t.Setenv("WHISPER_SUBTITLES_PROTECT", filepath.Join(root, "prot-link"))
	for out, want := range map[string]string{
		filepath.Join(root, "to-lib"):             rlib,
		filepath.Join(root, "to-lib", "new", "x"): rlib,
		filepath.Join(root, "to-prot", "Cars"):    rprot,
		prot:                                      rprot,
		free:                                      "",
		filepath.Join(free, "new"):                "",
	} {
		if got := protectedBy(out, lib); got != want {
			t.Errorf("protectedBy(%q) = %q, want %q", out, got, want)
		}
	}
}

// within reports whether p is dir or below it.
func within(p, dir string) bool {
	p, dir = filepath.Clean(p), filepath.Clean(dir)
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}
