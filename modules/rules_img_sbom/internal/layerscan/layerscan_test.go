package layerscan

import "testing"

func TestFillPURL(t *testing.T) {
	deb := PURLTemplate{Type: "deb", Name: "curl", Version: "8.5.0-2ubuntu10", Qualifiers: map[string]string{"arch": "amd64"}}
	for _, tc := range []struct {
		name   string
		t      PURLTemplate
		distro *Distro
		want   string
	}{
		{"debian", deb, &Distro{ID: "debian", VersionID: "12"}, "pkg:deb/debian/curl@8.5.0-2ubuntu10?arch=amd64&distro=debian-12"},
		// From a base image's SBOM, which has no ID_LIKE.
		{"ubuntu without ID_LIKE", deb, &Distro{ID: "ubuntu", VersionID: "26.04"}, "pkg:deb/ubuntu/curl@8.5.0-2ubuntu10?arch=amd64&distro=ubuntu-26.04"},
		{"deb on alpine", deb, &Distro{ID: "alpine", VersionID: "3.22"}, ""},
	} {
		if got := FillPURL(tc.t, tc.distro); got != tc.want {
			t.Errorf("%s: FillPURL() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A directory replaces a lower layer's file at its path, but not the lower
// layer's files in a directory at that path.
func TestShadowDirectories(t *testing.T) {
	s := NewShadow()
	s.Add(&Result{Dirs: []string{"/usr/bin/tool", "/usr/lib"}})
	if !s.Hides("/usr/bin/tool") {
		t.Error("the directory doesn't hide the file it replaces")
	}
	if s.Hides("/usr/lib/libc.so.6") {
		t.Error("the directory hides a file in it that it doesn't replace")
	}
}
