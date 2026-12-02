package layer

import (
	"archive/tar"
	"strings"
	"testing"
)

// setcap cap_setuid=+ep: revision 2 with the effective flag, then bit 7 in the
// low permitted word. The 0x80 byte cannot pass through a JSON string.
const capSetuidXattr = "\x01\x00\x00\x02\x80\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"

func TestPAXRecordsBase64(t *testing.T) {
	lm, err := ParseLayerMetadata(
		`{"pax_records_base64":{"SCHILY.xattr.security.capability":"AQAAAoAAAAAAAAAAAAAAAAAAAAA="}}`,
		map[string]string{
			"bin/x": `{"pax_records":{"SCHILY.xattr.user.team":"infra"},"pax_records_base64":{"SCHILY.xattr.user.raw":"/wA="}}`,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	hdr := &tar.Header{Name: "bin/x"}
	if err := lm.ApplyToHeader(hdr, "bin/x"); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"SCHILY.xattr.security.capability": capSetuidXattr,
		"SCHILY.xattr.user.team":           "infra",
		"SCHILY.xattr.user.raw":            "\xff\x00",
	}
	if len(hdr.PAXRecords) != len(want) {
		t.Fatalf("PAXRecords = %q, want %q", hdr.PAXRecords, want)
	}
	for k, v := range want {
		if got := hdr.PAXRecords[k]; got != v {
			t.Errorf("PAXRecords[%q] = %x, want %x", k, got, v)
		}
	}
}

func TestPAXRecordsBase64Errors(t *testing.T) {
	for name, tc := range map[string]struct {
		json, want string
	}{
		"invalid base64": {
			json: `{"pax_records_base64":{"SCHILY.xattr.user.raw":"not base64!"}}`,
			want: `pax_records_base64["SCHILY.xattr.user.raw"]`,
		},
		"key in both maps": {
			json: `{"pax_records":{"SCHILY.xattr.user.a":"x"},"pax_records_base64":{"SCHILY.xattr.user.a":"eA=="}}`,
			want: "set in both pax_records and pax_records_base64",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseLayerMetadata("", map[string]string{"f": tc.json})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
			_, err = ParseLayerMetadata(tc.json, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("default metadata: err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestDefaultUserXattrsSkipSymlinks(t *testing.T) {
	lm, err := ParseLayerMetadata(
		`{"pax_records":{"SCHILY.xattr.user.team":"infra","SCHILY.xattr.security.selinux":"l"},`+
			`"pax_records_base64":{"SCHILY.xattr.security.capability":"AQAAAoAAAAAAAAAAAAAAAAAAAAA="}}`,
		map[string]string{"explicit": `{"pax_records":{"SCHILY.xattr.user.mine":"yes"}}`},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		typeflag byte
		want     []string
	}{
		{"file", tar.TypeReg, []string{"user.team", "security.selinux", "security.capability"}},
		{"dir", tar.TypeDir, []string{"user.team", "security.selinux", "security.capability"}},
		{"link", tar.TypeSymlink, []string{"security.selinux", "security.capability"}},
		{"fifo", tar.TypeFifo, []string{"security.selinux", "security.capability"}},
		// A per-file override is applied as written, even on a symlink.
		{"explicit", tar.TypeSymlink, []string{"security.selinux", "security.capability", "user.mine"}},
	} {
		hdr := &tar.Header{Name: tc.name, Typeflag: tc.typeflag}
		if err := lm.ApplyToHeader(hdr, tc.name); err != nil {
			t.Fatal(err)
		}
		if len(hdr.PAXRecords) != len(tc.want) {
			t.Errorf("%s: PAXRecords = %q, want keys %q", tc.name, hdr.PAXRecords, tc.want)
			continue
		}
		for _, k := range tc.want {
			if _, ok := hdr.PAXRecords["SCHILY.xattr."+k]; !ok {
				t.Errorf("%s: missing %s in %q", tc.name, k, hdr.PAXRecords)
			}
		}
	}
	// The defaults themselves must stay intact for later entries.
	if _, ok := lm.Defaults.PAXRecords["SCHILY.xattr.user.team"]; !ok {
		t.Error("stripping user xattrs modified the shared defaults")
	}
}
