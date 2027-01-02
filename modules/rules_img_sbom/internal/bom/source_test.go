package bom_test

import (
	"encoding/json"
	"testing"

	cdx "github.com/CycloneDX/cyclonedx-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bazel-contrib/rules_img_sbom/internal/bom"
)

const testSerial = "urn:uuid:00000000-0000-5000-8000-000000000000"

func sourceDocument(components ...bom.Component) bom.Document {
	return bom.Document{
		Primary:      bom.Component{Ref: "image", Type: bom.TypeContainer, Name: "image"},
		Components:   components,
		Dependencies: map[string][]string{},
	}
}

func trivyProperties(c cdx.Component) map[string]string {
	out := map[string]string{}
	if c.Properties != nil {
		for _, p := range *c.Properties {
			out[p.Name] = p.Value
		}
	}
	return out
}

// spdxSourceInfos maps package names to their sourceInfo.
func spdxSourceInfos(t *testing.T, data []byte) map[string]string {
	t.Helper()
	var doc struct {
		Packages []struct {
			Name       string `json:"name"`
			SourceInfo string `json:"software_sourceInfo"`
		} `json:"@graph"`
	}
	require.NoError(t, json.Unmarshal(data, &doc))
	out := map[string]string{}
	for _, p := range doc.Packages {
		out[p.Name] = p.SourceInfo
	}
	return out
}

// Scanners look the advisories of Debian and Ubuntu up by source package: an
// operating system package names it the way Trivy writes and reads it.
func TestSourcePackages(t *testing.T) {
	for _, tc := range []struct {
		name       string
		purl       string
		wantProps  map[string]string
		wantSource string
	}{
		{
			name:       "deb",
			purl:       "pkg:deb/ubuntu/libssl3t64@3.5.5-1ubuntu3.7?arch=amd64&distro=ubuntu-26.04&upstream=openssl%403.5.5-1ubuntu3.7",
			wantProps:  map[string]string{"aquasecurity:trivy:SrcName": "openssl", "aquasecurity:trivy:SrcVersion": "3.5.5", "aquasecurity:trivy:SrcRelease": "1ubuntu3.7"},
			wantSource: "built package from: openssl 3.5.5-1ubuntu3.7",
		},
		{
			name:       "deb with an epoch",
			purl:       "pkg:deb/ubuntu/libattr1@1:2.5.2-4ubuntu0.1?upstream=attr%401%3A2.5.2-4ubuntu0.1",
			wantProps:  map[string]string{"aquasecurity:trivy:SrcName": "attr", "aquasecurity:trivy:SrcVersion": "2.5.2", "aquasecurity:trivy:SrcRelease": "4ubuntu0.1", "aquasecurity:trivy:SrcEpoch": "1"},
			wantSource: "built package from: attr 1:2.5.2-4ubuntu0.1",
		},
		{
			// dpkg leaves the source version out if it is the binary's.
			name:       "deb without a source version",
			purl:       "pkg:deb/debian/libc6@2.36-9?upstream=glibc",
			wantProps:  map[string]string{"aquasecurity:trivy:SrcName": "glibc"},
			wantSource: "built package from: glibc",
		},
		{
			name:       "rpm",
			purl:       "pkg:rpm/redhat/openssl-libs@3.0.7-25.el9_3?arch=x86_64&epoch=1&upstream=openssl-3.0.7-25.el9_3.src.rpm",
			wantProps:  map[string]string{"aquasecurity:trivy:SrcName": "openssl", "aquasecurity:trivy:SrcVersion": "3.0.7", "aquasecurity:trivy:SrcRelease": "25.el9_3", "aquasecurity:trivy:SrcEpoch": "1"},
			wantSource: "built package from: openssl 1:3.0.7-25.el9_3",
		},
		{
			name:       "apk",
			purl:       "pkg:apk/alpine/libcrypto3@3.3.2-r0?arch=x86_64&upstream=openssl",
			wantProps:  map[string]string{"aquasecurity:trivy:SrcName": "openssl"},
			wantSource: "built package from: openssl",
		},
		{
			name:      "deb without a source package",
			purl:      "pkg:deb/ubuntu/acl@2.3.2-2?os_name=ubuntu&os_version=26.04",
			wantProps: map[string]string{},
		},
		{
			name:      "not an operating system package",
			purl:      "pkg:golang/golang.org/x/sys@v0.48.0?upstream=nonsense",
			wantProps: map[string]string{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := sourceDocument(bom.Component{Ref: tc.purl, Type: bom.TypeLibrary, Name: "pkg", Version: "1", PURL: tc.purl})

			data, err := bom.WriteCycloneDX(doc, testSerial)
			require.NoError(t, err)
			written := components(decodeCycloneDX(t, data))[tc.purl]
			assert.Equal(t, tc.wantProps, trivyProperties(written))

			data, err = bom.WriteSPDX(doc, "https://example.com/doc")
			require.NoError(t, err)
			assert.Equal(t, tc.wantSource, spdxSourceInfos(t, data)["pkg"])
		})
	}
}

// A base SBOM that names the source packages (as Trivy makes them, without
// the upstream qualifier) passes them on to the SBOMs that inherit it, in
// either format.
func TestSourcePackagesSurviveInheritance(t *testing.T) {
	const purl = "pkg:deb/ubuntu/libssl3t64@3.5.5-1ubuntu3.7?arch=amd64&distro=ubuntu-26.04"
	cyclonedx := `{"bomFormat": "CycloneDX", "specVersion": "1.6", "version": 1,
		"metadata": {"component": {"bom-ref": "base", "type": "container", "name": "base"}},
		"components": [{"bom-ref": "libssl", "type": "library", "name": "libssl3t64", "version": "3.5.5-1ubuntu3.7", "purl": "` + purl + `",
			"properties": [
				{"name": "aquasecurity:trivy:SrcName", "value": "openssl"},
				{"name": "aquasecurity:trivy:SrcVersion", "value": "3.5.5"},
				{"name": "aquasecurity:trivy:SrcRelease", "value": "1ubuntu3.7"}
			]}]}`
	spdxBase := `{"spdxVersion": "SPDX-2.3", "SPDXID": "SPDXRef-DOCUMENT", "name": "base", "documentNamespace": "https://example.com/base",
		"creationInfo": {"created": "2026-01-01T00:00:00Z", "creators": ["Tool: trivy"]},
		"packages": [
			{"SPDXID": "SPDXRef-Image", "name": "base", "primaryPackagePurpose": "CONTAINER"},
			{"SPDXID": "SPDXRef-libssl", "name": "libssl3t64", "versionInfo": "3.5.5-1ubuntu3.7", "sourceInfo": "built package from: openssl 3.5.5-1ubuntu3.7",
				"externalRefs": [{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": "` + purl + `"}]}
		],
		"relationships": [
			{"spdxElementId": "SPDXRef-DOCUMENT", "relationshipType": "DESCRIBES", "relatedSpdxElement": "SPDXRef-Image"},
			{"spdxElementId": "SPDXRef-Image", "relationshipType": "CONTAINS", "relatedSpdxElement": "SPDXRef-libssl"}
		]}`
	for name, base := range map[string]string{"cyclonedx": cyclonedx, "spdx": spdxBase} {
		t.Run(name, func(t *testing.T) {
			doc, err := bom.ComposeManifest(manifest(t, bom.BaseInherit, base))
			require.NoError(t, err)

			data, err := bom.WriteCycloneDX(doc, testSerial)
			require.NoError(t, err)
			var libssl cdx.Component
			for _, c := range components(decodeCycloneDX(t, data)) {
				if c.PackageURL == purl {
					libssl = c
				}
			}
			assert.Equal(t, map[string]string{"aquasecurity:trivy:SrcName": "openssl", "aquasecurity:trivy:SrcVersion": "3.5.5", "aquasecurity:trivy:SrcRelease": "1ubuntu3.7"}, trivyProperties(libssl))

			data, err = bom.WriteSPDX(doc, "https://example.com/doc")
			require.NoError(t, err)
			assert.Equal(t, "built package from: openssl 3.5.5-1ubuntu3.7", spdxSourceInfos(t, data)["libssl3t64"])
		})
	}
}
