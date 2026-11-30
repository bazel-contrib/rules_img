package cst

import (
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/mtree"
)

func ptrStrings(s []string) *[]string { return &s }
func ptrInt64(v int64) *int64         { return &v }

func configFile() *v1.ConfigFile {
	return &v1.ConfigFile{
		Config: v1.Config{
			Env:          []string{"PATH=/usr/bin", "FOO=bar"},
			Cmd:          []string{"/bin/sh", "-c"},
			Entrypoint:   []string{"/entry"},
			Labels:       map[string]string{"maintainer": "team@example.com"},
			ExposedPorts: map[string]struct{}{"8080/tcp": {}},
			Volumes:      map[string]struct{}{"/data": {}},
			WorkingDir:   "/app",
			User:         "nobody",
		},
	}
}

func failures(results []result) []result {
	var out []result
	for _, r := range results {
		if !r.pass {
			out = append(out, r)
		}
	}
	return out
}

func TestCheckMetadataPass(t *testing.T) {
	mt := MetadataTest{
		EnvVars:      []EnvVar{{Key: "PATH", Value: "/usr/bin"}, {Key: "FOO", Value: "^b.r$", IsRegex: true}},
		Labels:       []Label{{Key: "maintainer", Value: ".*@example.com", IsRegex: true}},
		Cmd:          ptrStrings([]string{"/bin/sh", "-c"}),
		Entrypoint:   ptrStrings([]string{"/entry"}),
		ExposedPorts: []string{"8080/tcp"},
		Volumes:      []string{"/data"},
		Workdir:      "/app",
		User:         "nobody",
	}
	if f := failures(checkMetadata(configFile(), mt)); len(f) != 0 {
		t.Errorf("unexpected failures: %+v", f)
	}
}

func TestCheckMetadataFailures(t *testing.T) {
	mt := MetadataTest{
		EnvVars:      []EnvVar{{Key: "MISSING", Value: "x"}, {Key: "PATH", Value: "/wrong"}},
		Cmd:          ptrStrings([]string{"/other"}),
		ExposedPorts: []string{"9090/tcp"},
		Workdir:      "/wrong",
	}
	f := failures(checkMetadata(configFile(), mt))
	if len(f) != 5 {
		t.Errorf("expected 5 failures, got %d: %+v", len(f), f)
	}
}

func TestExposedPortBareNumberAlias(t *testing.T) {
	mt := MetadataTest{ExposedPorts: []string{"8080"}}
	if f := failures(checkMetadata(configFile(), mt)); len(f) != 0 {
		t.Errorf("bare port 8080 should match 8080/tcp: %+v", f)
	}
}

func mtreeEntries() map[string]mtree.ParsedEntry {
	return map[string]mtree.ParsedEntry{
		"hello.txt": {Path: "hello.txt", Keywords: map[string]string{"type": "file", "mode": "0644", "uid": "0", "gid": "0"}},
		"bin/app":   {Path: "bin/app", Keywords: map[string]string{"type": "file", "mode": "0755", "uid": "1000", "gid": "1000"}},
		"etc":       {Path: "etc", Keywords: map[string]string{"type": "dir", "mode": "0755", "uid": "0", "gid": "0"}},
	}
}

func TestCheckFileExistencePass(t *testing.T) {
	tests := []FileExistenceTest{
		{Path: "/hello.txt", ShouldExist: true, Permissions: "-rw-r--r--", Uid: ptrInt64(0)},
		{Path: "/bin/app", ShouldExist: true, Permissions: "-rwxr-xr-x", IsExecutableBy: "owner", Uid: ptrInt64(1000)},
		{Path: "/etc", ShouldExist: true, Permissions: "drwxr-xr-x"},
		{Path: "/nope", ShouldExist: false},
	}
	if f := failures(checkFileExistence(mtreeEntries(), tests, false)); len(f) != 0 {
		t.Errorf("unexpected failures: %+v", f)
	}
}

func TestCheckFileExistenceFailures(t *testing.T) {
	tests := []FileExistenceTest{
		{Path: "/hello.txt", ShouldExist: false},                           // exists but shouldn't
		{Path: "/missing", ShouldExist: true},                              // missing but should
		{Path: "/hello.txt", ShouldExist: true, Permissions: "-rwxr-xr-x"}, // wrong perms
		{Path: "/hello.txt", ShouldExist: true, Uid: ptrInt64(42)},         // wrong uid
		{Path: "/hello.txt", ShouldExist: true, IsExecutableBy: "owner"},   // not executable
	}
	f := failures(checkFileExistence(mtreeEntries(), tests, false))
	if len(f) != 5 {
		t.Errorf("expected 5 failures, got %d: %+v", len(f), f)
	}
}

func TestCheckFileExistenceNoMtree(t *testing.T) {
	tests := []FileExistenceTest{{Path: "/x", ShouldExist: true}}
	f := failures(checkFileExistence(nil, tests, false))
	if len(f) != 1 {
		t.Fatalf("expected 1 failure with no mtree, got %d", len(f))
	}
}

func TestUnsupportedCategories(t *testing.T) {
	st := &StructureTest{
		CommandTests:     []CommandTest{{Name: "a"}},
		FileContentTests: []FileContentTest{{Name: "b"}},
		LicenseTests:     []LicenseTest{{Debian: true}},
	}
	if cats := unsupportedCategories(st); len(cats) != 3 {
		t.Errorf("expected 3 unsupported categories, got %v", cats)
	}
	if cats := unsupportedCategories(&StructureTest{}); len(cats) != 0 {
		t.Errorf("expected 0 unsupported categories, got %v", cats)
	}
}

func TestModeString(t *testing.T) {
	cases := []struct {
		typ  string
		mode int64
		want string
	}{
		{"file", 0o644, "-rw-r--r--"},
		{"file", 0o755, "-rwxr-xr-x"},
		{"dir", 0o755, "drwxr-xr-x"},
		{"link", 0o777, "Lrwxrwxrwx"},
		{"file", 0o4755, "urwxr-xr-x"},
	}
	for _, c := range cases {
		if got := modeString(c.typ, c.mode); got != c.want {
			t.Errorf("modeString(%q, %#o) = %q, want %q", c.typ, c.mode, got, c.want)
		}
	}
}

func TestCanonicalPath(t *testing.T) {
	cases := map[string]string{
		"/hello.txt":  "hello.txt",
		"hello.txt":   "hello.txt",
		"./hello.txt": "hello.txt",
		"/etc/app/":   "etc/app",
		"/":           ".",
		"/a/../b":     "b",
	}
	for in, want := range cases {
		if got := canonicalPath(in); got != want {
			t.Errorf("canonicalPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// symlinkEntries models a merged-usr base image (/bin -> usr/bin) plus relative,
// absolute, dangling, and cyclic symlinks, with and without recorded modes.
func symlinkEntries() map[string]mtree.ParsedEntry {
	file := func(p, mode string) mtree.ParsedEntry {
		return mtree.ParsedEntry{Path: p, Keywords: map[string]string{"type": "file", "mode": mode, "uid": "0", "gid": "0"}}
	}
	dir := func(p string) mtree.ParsedEntry {
		return mtree.ParsedEntry{Path: p, Keywords: map[string]string{"type": "dir", "mode": "0755", "uid": "0", "gid": "0"}}
	}
	link := func(p, target string, withMode bool) mtree.ParsedEntry {
		kw := map[string]string{"type": "link", "link": target}
		if withMode {
			kw["mode"] = "0777"
		}
		return mtree.ParsedEntry{Path: p, Keywords: kw, Link: target}
	}
	return map[string]mtree.ParsedEntry{
		"usr":                dir("usr"),
		"usr/bin":            dir("usr/bin"),
		"usr/bin/app":        file("usr/bin/app", "0755"),
		"usr/bin/data":       file("usr/bin/data", "0644"),
		"usr/lib":            dir("usr/lib"),
		"bin":                link("bin", "usr/bin", true),
		"lib":                link("lib", "/usr/lib", true),
		"usr/bin/app-link":   link("usr/bin/app-link", "app", false),
		"usr/bin/data-link":  link("usr/bin/data-link", "data", true),
		"usr/bin/up-link":    link("usr/bin/up-link", "../bin/app", false),
		"usr/bin/abs-link":   link("usr/bin/abs-link", "/bin/app", false),
		"usr/bin/dangling":   link("usr/bin/dangling", "missing", true),
		"usr/bin/odd-mode":   {Path: "usr/bin/odd-mode", Keywords: map[string]string{"type": "link", "mode": "0755"}, Link: "app"},
		"usr/bin/escape":     link("usr/bin/escape", "../../../../usr/bin/app", false),
		"loop-a":             link("loop-a", "loop-b", true),
		"loop-b":             link("loop-b", "/loop-a", true),
		"usr/lib/libfoo.so":  file("usr/lib/libfoo.so", "0644"),
		"usr/lib/libfoo.so1": link("usr/lib/libfoo.so1", "libfoo.so", true),
	}
}

func TestCheckFileExistenceSymlinksPass(t *testing.T) {
	tests := []FileExistenceTest{
		// Symlinks in intermediate components are resolved.
		{Path: "/bin/app", ShouldExist: true, Permissions: "-rwxr-xr-x", IsExecutableBy: "any", Uid: ptrInt64(0)},
		{Path: "/lib/libfoo.so", ShouldExist: true},
		{Path: "/bin/app-link", ShouldExist: true, Permissions: "Lrwxrwxrwx"},
		// A final-component symlink is the link itself (lstat), whose mode is
		// always 0777 -- even when the mtree records none or another mode.
		{Path: "/bin", ShouldExist: true, Permissions: "Lrwxrwxrwx"},
		{Path: "/usr/bin/app-link", ShouldExist: true, Permissions: "Lrwxrwxrwx", IsExecutableBy: "other"},
		{Path: "/usr/bin/data-link", ShouldExist: true, Permissions: "Lrwxrwxrwx", IsExecutableBy: "any"},
		{Path: "/usr/bin/odd-mode", ShouldExist: true, Permissions: "Lrwxrwxrwx"},
		{Path: "/usr/bin/dangling", ShouldExist: true, Permissions: "Lrwxrwxrwx"},
		// A trailing slash resolves the final symlink and requires a directory.
		{Path: "/bin/", ShouldExist: true, Permissions: "drwxr-xr-x"},
		{Path: "/usr/bin/app/", ShouldExist: false},
		{Path: "/usr/bin/app-link/", ShouldExist: false},
		// Resolution failures mean the path does not exist.
		{Path: "/bin/nope", ShouldExist: false},
		{Path: "/usr/bin/dangling/x", ShouldExist: false},
		{Path: "/loop-a/x", ShouldExist: false},
		{Path: "/loop-a/", ShouldExist: false},
	}
	if f := failures(checkFileExistence(symlinkEntries(), tests, false)); len(f) != 0 {
		t.Errorf("unexpected failures: %+v", f)
	}
}

func TestCheckFileExistenceSymlinksFail(t *testing.T) {
	tests := []FileExistenceTest{
		{Path: "/bin/app", ShouldExist: false},                                    // exists via /bin -> usr/bin
		{Path: "/usr/bin/dangling", ShouldExist: false},                           // the link itself exists
		{Path: "/usr/bin/app-link", ShouldExist: true, Permissions: "-rwxr-xr-x"}, // link, not the target
		{Path: "/bin", ShouldExist: true, Permissions: "drwxr-xr-x"},              // link, not the target
		{Path: "/bin/app-link", ShouldExist: true, Uid: ptrInt64(0)},              // link records no uid
		{Path: "/usr/bin/app/", ShouldExist: true},                                // not a directory
		{Path: "/loop-a/x", ShouldExist: true},                                    // cycle
	}
	f := failures(checkFileExistence(symlinkEntries(), tests, false))
	if len(f) != len(tests) {
		t.Errorf("expected %d failures, got %d: %+v", len(tests), len(f), f)
	}
	for _, r := range f {
		t.Logf("%s: %s", r.name, r.msg)
	}
}

func TestResolvePath(t *testing.T) {
	entries := symlinkEntries()
	cases := []struct {
		in          string
		followFinal bool
		want        string
	}{
		{"bin/app", false, "usr/bin/app"},
		{"bin", false, "bin"},
		{"bin", true, "usr/bin"},
		{"bin/up-link", false, "usr/bin/up-link"},
		{"bin/up-link", true, "usr/bin/app"},
		{"usr/bin/abs-link", true, "usr/bin/app"},
		{"lib/libfoo.so1", true, "usr/lib/libfoo.so"},
		{"usr/bin/escape", true, "usr/bin/app"},
	}
	for _, c := range cases {
		got, ok, err := resolvePath(entries, c.in, c.followFinal)
		if err != nil || !ok {
			t.Errorf("resolvePath(%q, %v): ok=%v err=%v", c.in, c.followFinal, ok, err)
			continue
		}
		if got.Path != c.want {
			t.Errorf("resolvePath(%q, %v) = %q, want %q", c.in, c.followFinal, got.Path, c.want)
		}
	}
	if _, _, err := resolvePath(entries, "loop-a", true); err == nil {
		t.Error("expected a symlink loop error")
	}
	if e, ok, err := resolvePath(entries, "loop-a", false); err != nil || !ok || e.Path != "loop-a" {
		t.Errorf("lstat of a looping link should return the link: %+v %v %v", e, ok, err)
	}
}

func TestCheckFileExistenceFollowSymlinksPass(t *testing.T) {
	tests := []FileExistenceTest{
		// Final-component symlinks are followed (stat): checks see the target.
		{Path: "/bin", ShouldExist: true, Permissions: "drwxr-xr-x"},
		{Path: "/bin/app", ShouldExist: true, Permissions: "-rwxr-xr-x", IsExecutableBy: "any"},
		{Path: "/usr/bin/app-link", ShouldExist: true, Permissions: "-rwxr-xr-x", IsExecutableBy: "owner", Uid: ptrInt64(0)},
		{Path: "/usr/bin/up-link", ShouldExist: true, IsExecutableBy: "owner"},
		{Path: "/usr/bin/abs-link", ShouldExist: true, IsExecutableBy: "owner"},
		{Path: "/usr/bin/escape", ShouldExist: true, IsExecutableBy: "owner"},
		{Path: "/lib/libfoo.so1", ShouldExist: true, Permissions: "-rw-r--r--"},
		{Path: "/bin/", ShouldExist: true, Permissions: "drwxr-xr-x"},
		// Dangling and looping symlinks do not exist under stat semantics.
		{Path: "/usr/bin/dangling", ShouldExist: false},
		{Path: "/loop-a", ShouldExist: false},
	}
	if f := failures(checkFileExistence(symlinkEntries(), tests, true)); len(f) != 0 {
		t.Errorf("unexpected failures: %+v", f)
	}
}

func TestCheckFileExistenceFollowSymlinksFail(t *testing.T) {
	tests := []FileExistenceTest{
		{Path: "/usr/bin/data-link", ShouldExist: true, IsExecutableBy: "any"}, // link is 0777, target is not
		{Path: "/bin", ShouldExist: true, Permissions: "Lrwxrwxrwx"},           // never a link under stat
		{Path: "/usr/bin/dangling", ShouldExist: true},                         // target missing
		{Path: "/usr/bin/app-link", ShouldExist: false},                        // target exists
		{Path: "/usr/bin/app-link/", ShouldExist: true},                        // target is not a directory
		{Path: "/loop-a", ShouldExist: true},                                   // cycle
	}
	f := failures(checkFileExistence(symlinkEntries(), tests, true))
	if len(f) != len(tests) {
		t.Errorf("expected %d failures, got %d: %+v", len(tests), len(f), f)
	}
	for _, r := range f {
		t.Logf("%s: %s", r.name, r.msg)
	}
}
