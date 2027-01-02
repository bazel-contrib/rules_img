package bom_test

import (
	"testing"
	"time"

	"github.com/bazel-contrib/rules_img_sbom/internal/bom"
)

// Two SBOMs may give different packages the same local Ref: the second one is a
// component of its own, under a Ref of its own.
func TestMergeKeepsPackagesThatShareARef(t *testing.T) {
	b := bom.NewBuilder(bom.Component{Ref: "image"}, time.Time{})
	b.Merge(bom.Component{Ref: "libc", Name: "libc", PURL: "pkg:deb/debian/libc6@2.36?arch=amd64"})
	ref := b.Merge(bom.Component{Ref: "libc", Name: "libc", PURL: "pkg:deb/debian/libc6@2.36?arch=arm64"})
	if ref == "libc" {
		t.Fatalf("Merge() = %q: the arm64 package was merged into the amd64 one", ref)
	}
	if c := b.Component(ref); c == nil || c.PURL != "pkg:deb/debian/libc6@2.36?arch=arm64" {
		t.Errorf("component %q = %+v", ref, c)
	}
	// The same package again is merged into the one it is.
	if again := b.Merge(bom.Component{Ref: "libc", PURL: "pkg:deb/debian/libc6@2.36?arch=arm64&distro=debian-12"}); again != ref {
		t.Errorf("Merge() of the arm64 package again = %q, want %q", again, ref)
	}
}

// A component that gets its package URL through a merge is found by it later.
func TestMergeIndexesPackageURLsItAdds(t *testing.T) {
	b := bom.NewBuilder(bom.Component{Ref: "image"}, time.Time{})
	b.Merge(bom.Component{Ref: "a", Name: "tool"})
	b.Merge(bom.Component{Ref: "a", PURL: "pkg:generic/tool@1"})
	if got := b.Merge(bom.Component{Ref: "b", PURL: "pkg:generic/tool@1"}); got != "a" {
		t.Errorf("Merge() = %q, want the component that has the package URL, %q", got, "a")
	}
}

// Decoded versions that contain the delimiters of the identity don't make two
// packages the same.
func TestMergeDoesNotConfuseEscapedVersions(t *testing.T) {
	b := bom.NewBuilder(bom.Component{Ref: "image"}, time.Time{})
	b.Merge(bom.Component{Ref: "a", PURL: "pkg:generic/tool@1%26arch%3Damd64"})
	if got := b.Merge(bom.Component{Ref: "b", PURL: "pkg:generic/tool@1?arch=amd64"}); got != "b" {
		t.Errorf("Merge() = %q, want a component of its own", got)
	}
}

// An RPM without an epoch has epoch 0.
func TestMergeTreatsMissingRPMEpochAsZero(t *testing.T) {
	b := bom.NewBuilder(bom.Component{Ref: "image"}, time.Time{})
	b.Merge(bom.Component{Ref: "a", PURL: "pkg:rpm/redhat/bash@5.1-1?arch=x86_64"})
	if got := b.Merge(bom.Component{Ref: "b", PURL: "pkg:rpm/redhat/bash@5.1-1?arch=x86_64&epoch=0"}); got != "a" {
		t.Errorf("Merge() = %q, want the package without an epoch, %q", got, "a")
	}
	if got := b.Merge(bom.Component{Ref: "c", PURL: "pkg:rpm/redhat/bash@5.1-1?arch=x86_64&epoch=1"}); got != "c" {
		t.Errorf("Merge() = %q, want epoch 1 to be another package", got)
	}
}

// A component found by its Ref alone isn't the same package when the package
// URLs say otherwise.
func TestFindSameRequiresMatchingIdentity(t *testing.T) {
	b := bom.NewBuilder(bom.Component{Ref: "image"}, time.Time{})
	b.Add(bom.Component{Ref: "pkg:generic/b@1", PURL: "pkg:generic/a@1"})
	if got := b.FindSame(bom.Component{Ref: "pkg:generic/b@1", PURL: "pkg:generic/b@1"}); got != "" {
		t.Errorf("FindSame() = %q, want none", got)
	}
	if got := b.FindSame(bom.Component{Ref: "pkg:generic/b@1"}); got != "pkg:generic/b@1" {
		t.Errorf("FindSame() without a package URL = %q, want the Ref match", got)
	}
}

// The source package that a scan's package URL names stays when the package
// is merged into one without it.
func TestMergeKeepsSourceOfScannedPackage(t *testing.T) {
	b := bom.NewBuilder(bom.Component{Ref: "image"}, time.Time{})
	b.Add(bom.Component{Ref: "libc", Type: bom.TypeLibrary, PURL: "pkg:deb/debian/libc6@2.36-9?arch=amd64"})
	ref := b.Merge(bom.Component{Ref: "scanned", PURL: "pkg:deb/debian/libc6@2.36-9?arch=amd64&distro=debian-12&upstream=glibc"})
	if c := b.Component(ref); c == nil || c.Source.Name != "glibc" {
		t.Errorf("component %q = %+v, want the source package glibc", ref, c)
	}
}

// Maven artifacts of one version differ by classifier and type.
func TestMergeKeepsMavenClassifiersApart(t *testing.T) {
	b := bom.NewBuilder(bom.Component{Ref: "image"}, time.Time{})
	b.Merge(bom.Component{Ref: "x86", PURL: "pkg:maven/net.sf.jacob-projec/jacob@1.14.3?classifier=x86&type=dll"})
	if got := b.Merge(bom.Component{Ref: "x64", PURL: "pkg:maven/net.sf.jacob-projec/jacob@1.14.3?classifier=x64&type=dll"}); got != "x64" {
		t.Errorf("Merge() = %q, want the x64 artifact of its own", got)
	}
	b.Merge(bom.Component{Ref: "jar", PURL: "pkg:maven/org.example/lib@1"})
	if got := b.Merge(bom.Component{Ref: "jar2", PURL: "pkg:maven/org.example/lib@1?type=jar"}); got != "jar" {
		t.Errorf("Merge() = %q, want type=jar to be the default", got)
	}
}

func TestMergeKeepsSharedAncestorsIndependent(t *testing.T) {
	b := bom.NewBuilder(bom.Component{Ref: "image"}, time.Time{})
	shared := []bom.Component{{
		Ref: "upstream", Hashes: map[string]string{"SHA-256": "first"},
		CPEs: make([]string, 0, 1), Patches: make([]bom.Patch, 0, 1), ExternalBOMs: make([]bom.ExternalBOM, 0, 1),
	}}
	b.Merge(bom.Component{Ref: "fork1", Ancestors: shared})
	b.Merge(bom.Component{Ref: "fork2", Ancestors: shared})
	b.Merge(bom.Component{Ref: "fork1", Ancestors: []bom.Component{{
		Ref: "upstream", Description: "extra", Hashes: map[string]string{"SHA-512": "second"},
	}}})
	if a := b.Component("fork1").Ancestors[0]; a.Description != "extra" || len(a.Hashes) != 2 {
		t.Errorf("missing metadata for fork1: %+v", a)
	}
	if a := b.Component("fork2").Ancestors[0]; a.Description != "" || len(a.Hashes) != 1 {
		t.Errorf("metadata from fork1 leaked into fork2: %+v", a)
	}
	// Appends must not share the spare capacity in the original slices.
	for _, ref := range []string{"fork1", "fork2"} {
		b.Merge(bom.Component{Ref: ref, Ancestors: []bom.Component{{
			Ref: "upstream", CPEs: []string{ref}, Patches: []bom.Patch{{Name: ref}}, ExternalBOMs: []bom.ExternalBOM{{URL: ref}},
		}}})
	}
	for _, ref := range []string{"fork1", "fork2"} {
		a := b.Component(ref).Ancestors[0]
		if len(a.CPEs) != 1 || a.CPEs[0] != ref || len(a.Patches) != 1 || a.Patches[0].Name != ref || len(a.ExternalBOMs) != 1 || a.ExternalBOMs[0].URL != ref {
			t.Errorf("wrong ancestor metadata for %s: %+v", ref, a)
		}
	}
}
