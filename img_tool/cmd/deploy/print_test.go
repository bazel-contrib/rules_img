package deploy

import (
	"slices"
	"strings"
	"testing"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/push"
)

func TestParsePrintFilter(t *testing.T) {
	// "all" and listing every kind are the same selection, so neither can
	// silently drop a line. An empty --print leaves out referrers.
	allRefs := []push.PushedReference{
		{Ref: "reg/repo@sha256:aa"},
		{Ref: "reg/repo:latest", Tag: true},
		{Ref: "reg/repo@sha256:bb", Referrer: true},
	}

	cases := []struct {
		value string
		want  []string
	}{
		{"", []string{"reg/repo@sha256:aa", "reg/repo:latest"}},
		{"all", []string{"reg/repo@sha256:aa", "reg/repo:latest", "reg/repo@sha256:bb"}},
		{"tag,manifest,referrer", []string{"reg/repo@sha256:aa", "reg/repo:latest", "reg/repo@sha256:bb"}},
		{"manifest", []string{"reg/repo@sha256:aa"}},
		{"tag", []string{"reg/repo:latest"}},
		{"referrer", []string{"reg/repo@sha256:bb"}},
		{"tag,manifest", []string{"reg/repo@sha256:aa", "reg/repo:latest"}},
		{"none", nil},
		// "all" is the widest selection, so it wins wherever it appears.
		{"manifest,all", []string{"reg/repo@sha256:aa", "reg/repo:latest", "reg/repo@sha256:bb"}},
		// Whitespace and empty elements are tolerated, as for --sign_targets.
		{" manifest , tag ,", []string{"reg/repo@sha256:aa", "reg/repo:latest"}},
	}

	for _, tc := range cases {
		filter, err := parsePrintFilter(splitCommaList(tc.value))
		if err != nil {
			t.Errorf("parsePrintFilter(%q) returned error: %v", tc.value, err)
			continue
		}
		var out strings.Builder
		filter.printPushed(&out, allRefs)
		got := lines(out.String())
		if !slices.Equal(got, tc.want) {
			t.Errorf("--print=%q printed %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestParsePrintFilterRejectsUnknownKind(t *testing.T) {
	for _, value := range []string{"bogus", "tag,bogus", "manifests", "ALL"} {
		if _, err := parsePrintFilter(splitCommaList(value)); err == nil {
			t.Errorf("parsePrintFilter(%q) = nil error, want one", value)
		}
	}
}

func TestPrintFilterPrintRefs(t *testing.T) {
	refs := []string{"reg/repo:a", "reg/repo:b"}

	for _, tc := range []struct {
		value string
		want  []string
	}{
		{"", refs},
		{"tag", refs},
		{"manifest", nil},
		{"none", nil},
	} {
		filter, err := parsePrintFilter(splitCommaList(tc.value))
		if err != nil {
			t.Fatalf("parsePrintFilter(%q) returned error: %v", tc.value, err)
		}
		var out strings.Builder
		filter.printRefs(&out, printKindTag, refs)
		got := lines(out.String())
		if !slices.Equal(got, tc.want) {
			t.Errorf("--print=%q printed %q, want %q", tc.value, got, tc.want)
		}
	}
}

// TestPrintFilterZeroValueIsDefault pins the zero value, which every caller
// that does not configure a selection relies on: tags and manifests, but not
// referrers.
func TestPrintFilterZeroValueIsDefault(t *testing.T) {
	var filter printFilter
	parsed, err := parsePrintFilter(nil)
	if err != nil {
		t.Fatalf("parsePrintFilter(nil) returned error: %v", err)
	}
	for _, kind := range append(printKinds, "anything-else") {
		want := kind == printKindTag || kind == printKindManifest
		if got := filter.wants(kind); got != want {
			t.Errorf("zero printFilter wants(%q) = %v, want %v", kind, got, want)
		}
		if got := parsed.wants(kind); got != want {
			t.Errorf("default printFilter wants(%q) = %v, want %v", kind, got, want)
		}
	}
}

func lines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}
