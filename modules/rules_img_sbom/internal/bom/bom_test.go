package bom_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cdx "github.com/CycloneDX/cyclonedx-go"
	spdx "github.com/spdx/tools-golang/spdx/v3/v3_0"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bazel-contrib/rules_img_sbom/internal/bom"
	"github.com/bazel-contrib/rules_img_sbom/internal/graph"
)

const (
	imageDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	baseDigest  = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	sbomDigest  = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
)

// A base image SBOM as syft writes it: the image as metadata.component, an
// operating-system component (which grype needs to match distro packages) and
// the distro's packages.
const baseCycloneDX = `{
  "bomFormat": "CycloneDX",
  "specVersion": "1.6",
  "serialNumber": "urn:uuid:7a1e1a50-0d35-4b16-9c1e-4a8a4d1b0a01",
  "version": 1,
  "metadata": {"component": {"bom-ref": "base-image", "type": "container", "name": "debian", "version": "sha256:2222"}},
  "components": [
    {"bom-ref": "os-debian", "type": "operating-system", "name": "debian", "version": "12"},
    {"bom-ref": "pkg:deb/debian/libc6@2.36-9?arch=amd64", "type": "library", "name": "libc6", "version": "2.36-9",
     "purl": "pkg:deb/debian/libc6@2.36-9?arch=amd64", "licenses": [{"license": {"id": "LGPL-2.1-or-later"}}],
     "cpe": "cpe:2.3:a:libc6:libc6:2.36-9:*:*:*:*:*:*:*"}
  ]
}`

const baseSPDX = `{
  "spdxVersion": "SPDX-2.3",
  "dataLicense": "CC0-1.0",
  "SPDXID": "SPDXRef-DOCUMENT",
  "name": "debian",
  "documentNamespace": "https://example.com/spdxdocs/debian",
  "creationInfo": {"created": "2026-01-01T00:00:00Z", "creators": ["Tool: buildkit"]},
  "packages": [
    {"SPDXID": "SPDXRef-Image", "name": "debian", "versionInfo": "12", "downloadLocation": "NOASSERTION", "primaryPackagePurpose": "CONTAINER"},
    {"SPDXID": "SPDXRef-OS", "name": "debian", "versionInfo": "12", "downloadLocation": "NOASSERTION", "primaryPackagePurpose": "OPERATING-SYSTEM"},
    {"SPDXID": "SPDXRef-libc6", "name": "libc6", "versionInfo": "2.36-9", "downloadLocation": "NOASSERTION",
     "licenseDeclared": "LicenseRef-libc-extra",
     "externalRefs": [{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": "pkg:deb/debian/libc6@2.36-9?arch=amd64"}]}
  ],
  "hasExtractedLicensingInfos": [{"licenseId": "LicenseRef-libc-extra", "name": "libc extra", "extractedText": "some text"}],
  "relationships": [
    {"spdxElementId": "SPDXRef-DOCUMENT", "relationshipType": "DESCRIBES", "relatedSpdxElement": "SPDXRef-Image"},
    {"spdxElementId": "SPDXRef-Image", "relationshipType": "CONTAINS", "relatedSpdxElement": "SPDXRef-OS"},
    {"spdxElementId": "SPDXRef-Image", "relationshipType": "CONTAINS", "relatedSpdxElement": "SPDXRef-libc6"}
  ]
}`

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return path
}

// bazelGraph is an image whose layer depends on a Go module with an Apache-2.0 license.
func bazelGraph(t *testing.T, dir string) graph.GraphConfig {
	license := writeFile(t, dir, "license.json", `{"kind": {"identifier": "Apache-2.0", "name": "Apache License 2.0"}}`)
	// JSON-encode the path: Windows backslashes are not valid JSON escapes.
	licenseJSON, err := json.Marshal(license)
	require.NoError(t, err)
	metadata := writeFile(t, dir, "module.package-metadata.json", `{
		"purl": "pkg:golang/github.com/example/module@v1.2.3",
		"label": "@module//:package_metadata",
		"attributes": {"build.bazel.attribute.license": `+string(licenseJSON)+`}
	}`)
	return graph.GraphConfig{
		SchemaVersion: "1.0",
		RootTarget:    "//app:image",
		Nodes: []graph.NodeConfig{
			{Label: "//app:image"},
			{Label: "//app:layer"},
			{Label: "@module//:lib", MetadataFile: metadata},
		},
		Edges: []graph.EdgeConfig{
			{From: "//app:image", To: "//app:layer", Type: "depends_on"},
			{From: "//app:layer", To: "@module//:lib", Type: "depends_on"},
		},
	}
}

// baseOS is the reference of the operating system component of baseCycloneDX
// once inherited: its bom-ref, scoped to the document (it has no package URL).
func baseOS(t *testing.T) string {
	t.Helper()
	imported, err := bom.Read([]byte(baseCycloneDX))
	require.NoError(t, err)
	for _, c := range imported.Components {
		if c.Type == bom.TypeOperatingSystem {
			return c.Ref
		}
	}
	t.Fatal("baseCycloneDX has no operating system")
	return ""
}

func manifest(t *testing.T, mode, baseSBOM string) bom.Manifest {
	dir := t.TempDir()
	m := bom.Manifest{
		Name:       "app/image",
		Descriptor: platformDescriptor(imageDigest, "linux", "arm64", "v8"),
		Graph:      bazelGraph(t, dir),
		BaseImage:  &bom.BaseImage{Repository: "library/debian", Registries: []string{"index.docker.io"}, Digest: baseDigest},
		BaseMode:   mode,
	}
	if baseSBOM != "" {
		m.BaseSBOMs = []bom.BaseSBOM{{Path: writeFile(t, dir, "base.sbom", baseSBOM), Digest: sbomDigest}}
	}
	return m
}

func platformDescriptor(digest, os, arch, variant string) bom.Descriptor {
	d := bom.Descriptor{MediaType: "application/vnd.oci.image.manifest.v1+json", Digest: digest, Size: 100}
	d.Platform = &struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		Variant      string `json:"variant,omitempty"`
	}{OS: os, Architecture: arch, Variant: variant}
	return d
}

func decodeCycloneDX(t *testing.T, data []byte) cdx.BOM {
	t.Helper()
	var decoded cdx.BOM
	require.NoError(t, cdx.NewBOMDecoder(bytes.NewReader(data), cdx.BOMFileFormatJSON).Decode(&decoded))
	// "every component/service's bom-ref identifier must be unique across the
	// entire BOM", the primary component's too.
	refs := map[string]bool{}
	if decoded.Metadata != nil && decoded.Metadata.Component != nil && decoded.Metadata.Component.BOMRef != "" {
		refs[decoded.Metadata.Component.BOMRef] = true
	}
	if decoded.Components != nil {
		for _, c := range *decoded.Components {
			require.False(t, c.BOMRef != "" && refs[c.BOMRef], "the bom-ref %q is not unique", c.BOMRef)
			refs[c.BOMRef] = true
		}
	}
	return decoded
}

func components(b cdx.BOM) map[string]cdx.Component {
	out := map[string]cdx.Component{}
	if b.Components != nil {
		for _, c := range *b.Components {
			out[c.BOMRef] = c
		}
	}
	return out
}

func dependencies(b cdx.BOM) map[string][]string {
	out := map[string][]string{}
	if b.Dependencies != nil {
		for _, d := range *b.Dependencies {
			if d.Dependencies != nil {
				out[d.Ref] = *d.Dependencies
			}
		}
	}
	return out
}

// A built image has no package URL (where it is pushed is unknown when its
// SBOM is built): it is identified by its name and digest.
const imageRef = "app/image@sha256:1111111111111111111111111111111111111111111111111111111111111111"
const basePURL = "pkg:docker/library/debian@sha256:2222222222222222222222222222222222222222222222222222222222222222?repository_url=index.docker.io"

func TestManifestInheritsCycloneDX(t *testing.T) {
	doc, err := bom.ComposeManifest(manifest(t, bom.BaseInherit, baseCycloneDX))
	require.NoError(t, err)
	data, err := bom.WriteCycloneDX(doc, "urn:uuid:00000000-0000-5000-8000-000000000000")
	require.NoError(t, err)
	out := decodeCycloneDX(t, data)

	// The primary component is the image, by digest, named after its target and
	// platform.
	primary := out.Metadata.Component
	assert.Equal(t, cdx.ComponentTypeContainer, primary.Type)
	assert.Equal(t, "app/image (linux/arm64/v8)", primary.Name)
	assert.Equal(t, imageRef, primary.BOMRef)
	assert.Empty(t, primary.PackageURL, "a built image's repository is unknown")
	assert.Empty(t, primary.Version, "the digest is its hash, not a version")
	assert.Equal(t, "1111111111111111111111111111111111111111111111111111111111111111", (*primary.Hashes)[0].Value)

	all := components(out)
	require.Contains(t, all, basePURL)
	require.Contains(t, all, baseOS(t), "the operating system must be inherited, scanners need it")
	assert.Equal(t, cdx.ComponentTypeOS, all[baseOS(t)].Type)
	require.Contains(t, all, "pkg:deb/debian/libc6@2.36-9?arch=amd64")
	require.Contains(t, all, "pkg:golang/github.com/example/module@v1.2.3")
	assert.Equal(t, "Apache-2.0", (*all["pkg:golang/github.com/example/module@v1.2.3"].Licenses)[0].License.ID)
	assert.NotContains(t, all, "base-image", "the base SBOM's subject is the base image component")

	// The base image refers to the SBOM it inherited from.
	base := all[basePURL]
	require.NotNil(t, base.ExternalReferences)
	reference := (*base.ExternalReferences)[0]
	assert.Equal(t, cdx.ERTypeBOM, reference.Type)
	assert.Equal(t, "urn:cdx:7a1e1a50-0d35-4b16-9c1e-4a8a4d1b0a01/1", reference.URL)
	assert.Contains(t, reference.Comment, sbomDigest)

	deps := dependencies(out)
	assert.ElementsMatch(t, []string{basePURL, "pkg:golang/github.com/example/module@v1.2.3"}, deps[imageRef])
	assert.ElementsMatch(t, []string{baseOS(t), "pkg:deb/debian/libc6@2.36-9?arch=amd64"}, deps[basePURL])
}

func TestManifestReferencesBase(t *testing.T) {
	doc, err := bom.ComposeManifest(manifest(t, bom.BaseReference, baseCycloneDX))
	require.NoError(t, err)
	data, err := bom.WriteCycloneDX(doc, "urn:uuid:00000000-0000-5000-8000-000000000000")
	require.NoError(t, err)
	all := components(decodeCycloneDX(t, data))
	assert.NotContains(t, all, baseOS(t), "a reference does not copy the base's components")
	require.Contains(t, all, basePURL)
	assert.Equal(t, cdx.ERTypeBOM, (*all[basePURL].ExternalReferences)[0].Type)
}

func TestManifestInheritsSPDXAcrossFormats(t *testing.T) {
	doc, err := bom.ComposeManifest(manifest(t, bom.BaseInherit, baseSPDX))
	require.NoError(t, err)

	// Into CycloneDX: the purpose becomes the component type.
	data, err := bom.WriteCycloneDX(doc, "urn:uuid:00000000-0000-5000-8000-000000000000")
	require.NoError(t, err)
	all := components(decodeCycloneDX(t, data))
	var types []cdx.ComponentType
	for _, c := range all {
		types = append(types, c.Type)
	}
	assert.Contains(t, types, cdx.ComponentTypeOS)
	require.Contains(t, all, "pkg:deb/debian/libc6@2.36-9?arch=amd64")
	assert.Equal(t, "https://example.com/spdxdocs/debian", (*all[basePURL].ExternalReferences)[0].URL)

	// Into SPDX: the inherited LicenseRef keeps its extracted text, under an
	// id scoped to the document it came from, which the package refers to.
	data, err = bom.WriteSPDX(doc, bom.SPDXNamespace(imageRef))
	require.NoError(t, err)
	out := readSPDXOutput(t, data)
	extra := declaredLicense(t, out, "libc6")
	require.True(t, strings.HasPrefix(extra, "LicenseRef-") && strings.HasSuffix(extra, "-libc-extra"))
	require.Len(t, out.Elements.CustomLicenses(), 1)
	license := out.Elements.CustomLicenses()[0]
	assert.Equal(t, out.ID+"#"+extra, license.GetID())
	assert.Equal(t, "some text", license.GetText())
	require.Len(t, out.RootElements, 1)
	image := out.RootElements[0].(*spdx.SBOM).RootElements[0].(*spdx.Package)
	assert.Equal(t, out.ID+"#Image", image.ID)
	assert.Equal(t, spdx.SoftwarePurpose_Container, image.PrimaryPurpose)

	// Read it back as the base of another image.
	imported, err := bom.Read(data)
	require.NoError(t, err)
	require.Len(t, imported.Described, 1)
	assert.Contains(t, imported.Dependencies[imported.Described[0].Ref], basePURL)
	var purposes []string
	var refs []bom.ExternalBOM
	for _, c := range imported.Components {
		purposes = append(purposes, c.Type)
		if c.PURL == basePURL {
			refs = c.ExternalBOMs
		}
	}
	assert.Contains(t, purposes, bom.TypeOperatingSystem)
	require.Len(t, refs, 1)
	assert.Equal(t, "https://example.com/spdxdocs/debian", refs[0].URL)
	assert.NotEmpty(t, refs[0].SHA256)
}

func TestManifestUnwrapsAttestations(t *testing.T) {
	statement, err := json.Marshal(map[string]any{
		"_type":         "https://in-toto.io/Statement/v1",
		"predicateType": "https://cyclonedx.org/bom",
		"subject":       []any{map[string]any{"digest": map[string]string{"sha256": "2222"}}},
		"predicate":     json.RawMessage(baseCycloneDX),
	})
	require.NoError(t, err)
	bundle, err := json.Marshal(map[string]any{
		"mediaType": "application/vnd.dev.sigstore.bundle.v0.3+json",
		"dsseEnvelope": map[string]any{
			"payloadType": "application/vnd.in-toto+json",
			"payload":     base64.StdEncoding.EncodeToString(statement),
			"signatures":  []any{map[string]string{"sig": "c2ln"}},
		},
	})
	require.NoError(t, err)

	doc, err := bom.ComposeManifest(manifest(t, bom.BaseInherit, string(bundle)))
	require.NoError(t, err)
	refs := map[string]bool{}
	for _, c := range doc.Components {
		refs[c.Ref] = true
	}
	assert.True(t, refs[baseOS(t)], "the SBOM inside the sigstore bundle should be inherited")
}

// Cosign's tag-scheme attestations (sha256-<hex>.att) are DSSE envelopes of
// in-toto v0.1 statements, and distroless records the SPDX document in them as
// a JSON string.
func TestManifestUnwrapsCosignTagAttestations(t *testing.T) {
	statement, err := json.Marshal(map[string]any{
		"_type":         "https://in-toto.io/Statement/v0.1",
		"predicateType": "https://spdx.dev/Document",
		"subject":       []any{map[string]any{"name": "gcr.io/distroless/static", "digest": map[string]string{"sha256": "2222"}}},
		"predicate":     baseSPDX,
	})
	require.NoError(t, err)
	envelope, err := json.Marshal(map[string]any{
		"payloadType": "application/vnd.in-toto+json",
		"payload":     base64.StdEncoding.EncodeToString(statement),
		"signatures":  []any{map[string]string{"keyid": "", "sig": "c2ln"}},
	})
	require.NoError(t, err)

	doc, err := bom.ComposeManifest(manifest(t, bom.BaseInherit, string(envelope)))
	require.NoError(t, err)
	purls := map[string]bool{}
	for _, c := range doc.Components {
		purls[c.PURL] = true
	}
	assert.True(t, purls["pkg:deb/debian/libc6@2.36-9?arch=amd64"], "the SPDX document inside the DSSE envelope should be inherited")
}

func TestManifestSkipsUnreadableBaseSBOM(t *testing.T) {
	m := manifest(t, bom.BaseInherit, `{"not": "an sbom"}`)
	var log strings.Builder
	m.Log = &log
	doc, err := bom.ComposeManifest(m)
	require.NoError(t, err)
	assert.Contains(t, log.String(), "skipping base SBOM")
	assert.Len(t, doc.Components, 2, "the base image and the Bazel package")
}

// A null package in a base SPDX SBOM makes it unreadable, not the composition
// crash: the next base SBOM is tried.
func TestManifestSkipsSPDXWithNullPackage(t *testing.T) {
	m := manifest(t, bom.BaseInherit, `{"spdxVersion": "SPDX-2.3", "SPDXID": "SPDXRef-DOCUMENT", "packages": [null], "relationships": [{"spdxElementId": "SPDXRef-DOCUMENT", "relationshipType": "DESCRIBES", "relatedSpdxElement": "SPDXRef-x"}]}`)
	// The next candidate is used.
	m.BaseSBOMs = append(m.BaseSBOMs, bom.BaseSBOM{Path: writeFile(t, t.TempDir(), "next.sbom", baseCycloneDX), Digest: sbomDigest})
	var log strings.Builder
	m.Log = &log
	doc, err := bom.ComposeManifest(m)
	require.NoError(t, err)
	assert.Contains(t, log.String(), "skipping base SBOM")
	names := map[string]bool{}
	for _, c := range doc.Components {
		names[c.Name] = true
	}
	assert.True(t, names["libc6"], "a package of the next base SBOM is inherited")
}

// An SBOM of the index the base was selected from describes every platform:
// without a part about the base manifest, it is only referenced.
func TestManifestOnlyReferencesIndexSBOMOfBase(t *testing.T) {
	m := manifest(t, bom.BaseInherit, baseCycloneDX)
	m.BaseSBOMs[0].Scope = "index"
	var log strings.Builder
	m.Log = &log
	doc, err := bom.ComposeManifest(m)
	require.NoError(t, err)
	for _, c := range doc.Components {
		assert.NotEqual(t, "libc6", c.Name, "a package of the index's SBOM was inherited")
	}
	assert.Contains(t, log.String(), "only referenced")
}

func TestIndex(t *testing.T) {
	dir := t.TempDir()
	child, err := bom.ComposeManifest(manifest(t, bom.BaseInherit, baseCycloneDX))
	require.NoError(t, err)
	childSBOM, err := bom.WriteCycloneDX(child, "urn:uuid:11111111-1111-5111-8111-111111111111")
	require.NoError(t, err)

	descriptor := platformDescriptor(imageDigest, "linux", "arm64", "v8")
	// The index is a target of its own, named differently from its child.
	composeIndex := func(mode string) bom.Document {
		doc, err := bom.ComposeIndex(bom.Index{
			Name:       "app/index",
			Descriptor: bom.Descriptor{MediaType: "application/vnd.oci.image.index.v1+json", Digest: baseDigest, Size: 50},
			Children:   []bom.Child{{Descriptor: descriptor, SBOM: writeFile(t, dir, "child.json", string(childSBOM)), SBOMArtifact: sbomDigest}},
			Mode:       mode,
		})
		require.NoError(t, err)
		return doc
	}
	index := func(mode string) cdx.BOM {
		data, err := bom.WriteCycloneDX(composeIndex(mode), "urn:uuid:00000000-0000-5000-8000-000000000000")
		require.NoError(t, err)
		return decodeCycloneDX(t, data)
	}
	// The child's entry is the primary component of its own SBOM: the same
	// reference and name.
	childPrimary := decodeCycloneDX(t, childSBOM).Metadata.Component
	const childRef = "app/image@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	require.Equal(t, childRef, childPrimary.BOMRef)
	checkChild := func(t *testing.T, out cdx.BOM) {
		assert.Equal(t, "app/index@sha256:2222222222222222222222222222222222222222222222222222222222222222", out.Metadata.Component.BOMRef)
		assert.Equal(t, "app/index (multi-arch)", out.Metadata.Component.Name)
		assert.Empty(t, out.Metadata.Component.PackageURL)
		all := components(out)
		require.Contains(t, all, childRef)
		assert.Equal(t, childPrimary.Name, all[childRef].Name)
		assert.Equal(t, "app/image (linux/arm64/v8)", all[childRef].Name)
		assert.Empty(t, all[childRef].PackageURL)
		assert.Empty(t, all[childRef].Description)
		assert.Equal(t, []cdx.Hash{{Algorithm: cdx.HashAlgoSHA256, Value: "1111111111111111111111111111111111111111111111111111111111111111"}}, *all[childRef].Hashes)
		reference := (*all[childRef].ExternalReferences)[0]
		assert.Equal(t, cdx.ERTypeBOM, reference.Type)
		assert.Equal(t, "urn:cdx:"+strings.TrimPrefix(decodeCycloneDX(t, childSBOM).SerialNumber, "urn:uuid:")+"/1", reference.URL)
		assert.Equal(t, []cdx.Hash{{Algorithm: cdx.HashAlgoSHA256, Value: sha256Hex(childSBOM)}}, *reference.Hashes)
	}

	t.Run("reference", func(t *testing.T) {
		// A list of the manifests and their SBOMs, nothing else.
		out := index(bom.IndexReference)
		checkChild(t, out)
		assert.Len(t, *out.Components, 1, "only the manifests")
		assert.Nil(t, out.Dependencies, "no dependency graph")
		assert.Empty(t, (*components(out)[childRef].ExternalReferences)[0].Comment, "no comment on the reference")

		// SPDX keeps the relationship that connects the manifest to the index.
		spdx, err := bom.WriteSPDX(composeIndex(bom.IndexReference), bom.SPDXNamespace("app/index"))
		require.NoError(t, err)
		assert.Contains(t, string(spdx), `"relationshipType":"dependsOn"`)
	})

	t.Run("child without an SBOM", func(t *testing.T) {
		doc, err := bom.ComposeIndex(bom.Index{
			Name:       "app/index",
			Descriptor: bom.Descriptor{MediaType: "application/vnd.oci.image.index.v1+json", Digest: baseDigest, Size: 50},
			Children:   []bom.Child{{Descriptor: descriptor}},
			Mode:       bom.IndexReference,
		})
		require.NoError(t, err)
		require.Len(t, doc.Components, 1)
		assert.Equal(t, "app/index (linux/arm64/v8)", doc.Components[0].Name, "named after the index and its platform")
	})

	t.Run("aggregate without publishing the children's SBOMs", func(t *testing.T) {
		doc, err := bom.ComposeIndex(bom.Index{
			Name:                "app/image",
			Descriptor:          bom.Descriptor{MediaType: "application/vnd.oci.image.index.v1+json", Digest: baseDigest, Size: 50},
			Children:            []bom.Child{{Descriptor: descriptor, SBOM: writeFile(t, dir, "child.json", string(childSBOM)), SBOMArtifact: sbomDigest}},
			Mode:                bom.IndexAggregate,
			OmitChildReferences: true,
		})
		require.NoError(t, err)
		data, err := bom.WriteCycloneDX(doc, "urn:uuid:00000000-0000-5000-8000-000000000000")
		require.NoError(t, err)
		all := components(decodeCycloneDX(t, data))
		require.Contains(t, all, childRef)
		assert.Nil(t, all[childRef].ExternalReferences, "no reference to an SBOM that isn't published")
		require.Contains(t, all, "pkg:golang/github.com/example/module@v1.2.3", "the packages are still aggregated")
	})

	t.Run("aggregate", func(t *testing.T) {
		// What a scanner given the index needs: the packages of its manifests.
		out := index(bom.IndexAggregate)
		checkChild(t, out)
		all := components(out)
		require.Contains(t, all, "pkg:golang/github.com/example/module@v1.2.3")
		require.Contains(t, all, baseOS(t))
		require.Contains(t, all, basePURL)
		// The child SBOM's subject is the child component, not another one.
		described := 0
		for _, c := range *out.Components {
			if c.Hashes != nil && (*c.Hashes)[0].Value == strings.TrimPrefix(imageDigest, "sha256:") {
				described++
			}
		}
		assert.Equal(t, 1, described, "the child SBOM's subject is the child component")
		deps := dependencies(out)
		assert.ElementsMatch(t, []string{basePURL, "pkg:golang/github.com/example/module@v1.2.3"}, deps[childRef])
		assert.ElementsMatch(t, []string{baseOS(t), "pkg:deb/debian/libc6@2.36-9?arch=amd64"}, deps[basePURL])
		assert.Contains(t, (*components(out)[childRef].ExternalReferences)[0].Comment, sbomDigest, "the reference says which OCI artifact carries the SBOM")
	})
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestDeterministic(t *testing.T) {
	m := manifest(t, bom.BaseInherit, baseSPDX)
	var outputs [][]byte
	for range 2 {
		doc, err := bom.ComposeManifest(m)
		require.NoError(t, err)
		cyclonedx, err := bom.WriteCycloneDX(doc, "urn:uuid:00000000-0000-5000-8000-000000000000")
		require.NoError(t, err)
		spdx, err := bom.WriteSPDX(doc, bom.SPDXNamespace(imageRef))
		require.NoError(t, err)
		outputs = append(outputs, append(cyclonedx, spdx...))
	}
	assert.Equal(t, string(outputs[0]), string(outputs[1]))
}

func TestManifestPrefersBaseSBOMInItsFormat(t *testing.T) {
	dir := t.TempDir()
	cyclonedx := bom.BaseSBOM{Path: writeFile(t, dir, "base.cdx.json", baseCycloneDX), Format: "cyclonedx", Scope: "manifest"}
	spdx := bom.BaseSBOM{Path: writeFile(t, dir, "base.spdx.json", baseSPDX), Format: "spdx", Scope: "manifest"}
	reference := func(format string, sboms ...bom.BaseSBOM) string {
		m := manifest(t, bom.BaseReference, "")
		m.Format = format
		m.BaseSBOMs = sboms
		doc, err := bom.ComposeManifest(m)
		require.NoError(t, err)
		for _, c := range doc.Components {
			if c.Ref == basePURL {
				return c.ExternalBOMs[0].URL
			}
		}
		t.Fatal("no base image component")
		return ""
	}
	const cyclonedxURL = "urn:cdx:7a1e1a50-0d35-4b16-9c1e-4a8a4d1b0a01/1"
	const spdxURL = "https://example.com/spdxdocs/debian"

	// Each format builds on the base SBOM in its own format, whatever the order.
	assert.Equal(t, cyclonedxURL, reference("cyclonedx", spdx, cyclonedx))
	assert.Equal(t, spdxURL, reference("spdx", cyclonedx, spdx))

	// But an SBOM of the base manifest beats one of its index, whatever its format.
	indexSPDX := spdx
	indexSPDX.Scope = "index"
	assert.Equal(t, cyclonedxURL, reference("spdx", indexSPDX, cyclonedx))
}

// A stub base SBOM, as attached to images whose full SBOM lives in an SBOM
// database: nothing but the image, with a reference to the full SBOM.
const baseStubCycloneDX = `{
  "bomFormat": "CycloneDX",
  "specVersion": "1.6",
  "serialNumber": "urn:uuid:7a1e1a50-0d35-4b16-9c1e-4a8a4d1b0a02",
  "version": 1,
  "metadata": {"component": {"bom-ref": "base-image", "type": "container", "name": "debian", "version": "sha256:2222",
    "externalReferences": [{"type": "bom", "url": "https://sboms.example.com/fetch/42", "comment": "SBOM in the SBOM database",
      "hashes": [{"alg": "SHA-256", "content": "4444444444444444444444444444444444444444444444444444444444444444"}]}]}},
  "components": []
}`

func TestManifestForwardsReferencesOfStubBaseSBOM(t *testing.T) {
	for _, mode := range []string{bom.BaseInherit, bom.BaseReference} {
		t.Run(mode, func(t *testing.T) {
			doc, err := bom.ComposeManifest(manifest(t, mode, baseStubCycloneDX))
			require.NoError(t, err)
			data, err := bom.WriteCycloneDX(doc, "urn:uuid:00000000-0000-5000-8000-000000000000")
			require.NoError(t, err)
			all := components(decodeCycloneDX(t, data))
			require.Contains(t, all, basePURL)
			require.NotNil(t, all[basePURL].ExternalReferences)
			references := *all[basePURL].ExternalReferences
			require.Len(t, references, 1, "only the SBOM the stub refers to, not the stub")
			assert.Equal(t, cdx.ERTypeBOM, references[0].Type)
			assert.Equal(t, "https://sboms.example.com/fetch/42", references[0].URL)
			assert.Equal(t, "SBOM in the SBOM database", references[0].Comment)
			require.NotNil(t, references[0].Hashes)
			assert.Equal(t, "4444444444444444444444444444444444444444444444444444444444444444", (*references[0].Hashes)[0].Value)
		})
	}
}

// A base SBOM with packages of its own is still referred to, next to the SBOMs
// it points to: the inherited packages come from it.
func TestManifestKeepsReferenceOfFullBaseSBOMThatForwards(t *testing.T) {
	full := strings.Replace(baseStubCycloneDX, `"components": []`,
		`"components": [{"bom-ref": "pkg:deb/debian/libc6@2.36", "type": "library", "name": "libc6", "version": "2.36", "purl": "pkg:deb/debian/libc6@2.36"}]`, 1)
	doc, err := bom.ComposeManifest(manifest(t, bom.BaseReference, full))
	require.NoError(t, err)
	data, err := bom.WriteCycloneDX(doc, "urn:uuid:00000000-0000-5000-8000-000000000000")
	require.NoError(t, err)
	all := components(decodeCycloneDX(t, data))
	require.NotNil(t, all[basePURL].ExternalReferences)
	references := *all[basePURL].ExternalReferences
	require.Len(t, references, 2, "the base SBOM, and the SBOM it refers to")
	assert.Equal(t, "urn:cdx:7a1e1a50-0d35-4b16-9c1e-4a8a4d1b0a02/1", references[0].URL)
	assert.Equal(t, "https://sboms.example.com/fetch/42", references[1].URL)
}

// A stub whose subject has the base image's package URL as its bom-ref still
// forwards to the SBOMs it points to.
func TestManifestForwardsReferencesOfStubNamedAfterBase(t *testing.T) {
	stub := strings.Replace(baseStubCycloneDX, `"bom-ref": "base-image"`, `"bom-ref": "`+basePURL+`"`, 1)
	doc, err := bom.ComposeManifest(manifest(t, bom.BaseReference, stub))
	require.NoError(t, err)
	data, err := bom.WriteCycloneDX(doc, "urn:uuid:00000000-0000-5000-8000-000000000000")
	require.NoError(t, err)
	all := components(decodeCycloneDX(t, data))
	require.NotNil(t, all[basePURL].ExternalReferences)
	references := *all[basePURL].ExternalReferences
	require.Len(t, references, 1)
	assert.Equal(t, "https://sboms.example.com/fetch/42", references[0].URL)
}

// SPDX 3 can forward a reference with a SHA-256 checksum directly.
func TestManifestForwardsSPDXStubWithoutSHA1(t *testing.T) {
	stub := `{
  "spdxVersion": "SPDX-2.3",
  "dataLicense": "CC0-1.0",
  "SPDXID": "SPDXRef-DOCUMENT",
  "name": "debian",
  "documentNamespace": "https://example.com/spdxdocs/debian-stub",
  "creationInfo": {"created": "2026-01-01T00:00:00Z", "creators": ["Tool: stub"]},
  "externalDocumentRefs": [{"externalDocumentId": "DocumentRef-full", "spdxDocument": "https://sboms.example.com/spdx/42",
    "checksum": {"algorithm": "SHA256", "checksumValue": "4444444444444444444444444444444444444444444444444444444444444444"}}],
  "packages": [{"SPDXID": "SPDXRef-Image", "name": "debian", "downloadLocation": "NOASSERTION", "primaryPackagePurpose": "CONTAINER"}],
  "relationships": [
    {"spdxElementId": "SPDXRef-DOCUMENT", "relationshipType": "DESCRIBES", "relatedSpdxElement": "SPDXRef-Image"},
    {"spdxElementId": "SPDXRef-Image", "relationshipType": "DESCRIBED_BY", "relatedSpdxElement": "DocumentRef-full:SPDXRef-Image"}
  ]
}`
	doc, err := bom.ComposeManifest(manifest(t, bom.BaseReference, stub))
	require.NoError(t, err)
	data, err := bom.WriteSPDX(doc, bom.SPDXNamespace(imageRef))
	require.NoError(t, err)
	out, err := bom.Read(data)
	require.NoError(t, err)
	var uris []string
	for _, c := range out.Components {
		for _, ref := range c.ExternalBOMs {
			uris = append(uris, ref.URL)
			assert.Equal(t, strings.Repeat("4", 64), ref.SHA256)
		}
	}
	assert.Equal(t, []string{"https://sboms.example.com/spdx/42"}, uris)
}

func TestLocalPatchMetadata(t *testing.T) {
	dir := t.TempDir()
	m := manifest(t, bom.BaseIgnore, "")
	m.Graph = bazelGraph(t, dir)
	patch := writeFile(t, dir, "patch.json", `{
        "type":"unofficial", "file":"patches/fix.patch",
        "file_exec_path":"external/private-repo/patches/fix.patch",
        "description":"Local change",
        "integrity":["sha256-EbbT7lVO7feSmZBamPm5oE5JghC1nxUJTJFskdFQ51Q="]
    }`)
	paths, err := json.Marshal([]string{patch})
	require.NoError(t, err)
	writeFile(t, dir, "module.package-metadata.json", `{
        "purl":"pkg:generic/local@1", "label":"@module//:package_metadata",
        "attributes":{"build.bazel.attribute.patch":`+string(paths)+`}
    }`)
	doc, err := bom.ComposeManifest(m)
	require.NoError(t, err)
	spdxData, err := bom.WriteSPDX(doc, bom.SPDXNamespace(imageRef))
	require.NoError(t, err)
	cdxData, err := bom.WriteCycloneDX(doc, bom.CycloneDXSerial(imageRef))
	require.NoError(t, err)
	for _, data := range [][]byte{spdxData, cdxData} {
		assert.Contains(t, string(data), "patches/fix.patch")
		assert.NotContains(t, string(data), "private-repo")
	}

	// The error from the upstream decoder must identify the affected target.
	writeFile(t, dir, "patch.json", `{"type":"backport","url":"https://example.com/fix.patch","integrity":["sha256-AAAA"]}`)
	_, err = bom.ComposeManifest(m)
	require.ErrorContains(t, err, "@module//:lib")
	assert.ErrorContains(t, err, "sha256")
}

func TestInheritBaseImageHistory(t *testing.T) {
	base := bom.Document{Primary: bom.Component{
		Ref: "image", Name: "base", Type: bom.TypeContainer,
		Ancestors: []bom.Component{{Ref: "upstream", Name: "upstream", Type: bom.TypeContainer}},
		Patches:   []bom.Patch{{Name: "backport", URL: "https://example.com/fix.patch"}},
	}}
	data, err := bom.WriteSPDX(base, bom.SPDXNamespace("base"))
	require.NoError(t, err)
	m := manifest(t, bom.BaseInherit, string(data))
	m.OmitPackageMetadata = true
	doc, err := bom.ComposeManifest(m)
	require.NoError(t, err)
	require.Len(t, doc.Components, 1, "history stays outside the installed inventory")
	pulled := doc.Components[0]
	assert.Equal(t, m.BaseImage.Repository, pulled.Name)
	assert.Equal(t, map[string][]string{doc.Primary.Ref: {pulled.Ref}}, doc.Dependencies)
	require.Len(t, pulled.Ancestors, 1)
	assert.Equal(t, "upstream", pulled.Ancestors[0].Name)
	assert.Equal(t, base.Primary.Patches, pulled.Patches)

	data, err = bom.WriteCycloneDX(doc, bom.CycloneDXSerial(imageRef))
	require.NoError(t, err)
	pedigree := components(decodeCycloneDX(t, data))[pulled.Ref].Pedigree
	require.NotNil(t, pedigree)
	require.NotNil(t, pedigree.Ancestors)
	require.Len(t, *pedigree.Ancestors, 1)
	assert.Equal(t, "upstream", (*pedigree.Ancestors)[0].Name)
	require.NotNil(t, pedigree.Patches)
	require.Len(t, *pedigree.Patches, 1)
	assert.Equal(t, base.Primary.Patches[0].URL, (*pedigree.Patches)[0].Diff.URL)
}

func TestNestedAncestorsAcrossFormats(t *testing.T) {
	doc := bom.Document{
		Primary: bom.Component{Ref: "image", Type: bom.TypeContainer, Name: "app"},
		Components: []bom.Component{{
			Ref: "pkg:generic/fork@1", PURL: "pkg:generic/fork@1", Name: "fork", Type: bom.TypeLibrary,
			Ancestors: []bom.Component{{
				Ref: "pkg:generic/middle@1", PURL: "pkg:generic/middle@1", Name: "middle", Type: bom.TypeLibrary,
				Ancestors: []bom.Component{{
					Ref: "pkg:generic/original@1", PURL: "pkg:generic/original@1", Name: "original", Type: bom.TypeLibrary,
				}},
			}},
		}},
	}
	data, err := bom.WriteSPDX(doc, bom.SPDXNamespace("image"))
	require.NoError(t, err)
	imported, err := bom.Read(data)
	require.NoError(t, err)
	require.Len(t, imported.Components, 1)
	doc.Components = imported.Components
	cdxData, err := bom.WriteCycloneDX(doc, bom.CycloneDXSerial("image"))
	require.NoError(t, err)
	imported, err = bom.Read(cdxData)
	require.NoError(t, err)
	require.Len(t, imported.Components, 1)
	require.Len(t, imported.Components[0].Ancestors, 1)
	middle := imported.Components[0].Ancestors[0]
	assert.Equal(t, "middle", middle.Name)
	require.Len(t, middle.Ancestors, 1)
	assert.Equal(t, "original", middle.Ancestors[0].Name)

	// A cyclic relationship from a registry cannot be rendered as a tree.
	var graph struct {
		Context string           `json:"@context"`
		Nodes   []map[string]any `json:"@graph"`
	}
	require.NoError(t, json.Unmarshal(data, &graph))
	for _, node := range graph.Nodes {
		if node["relationshipType"] == "descendantOf" {
			node["to"] = []any{node["from"]}
			break
		}
	}
	cyclic, err := json.Marshal(graph)
	require.NoError(t, err)
	_, err = bom.Read(cyclic)
	require.ErrorContains(t, err, "cycle")
}

func TestJSONLDContextForms(t *testing.T) {
	data, err := bom.WriteSPDX(bom.Document{Primary: bom.Component{Ref: "img", Name: "img", Type: bom.TypeContainer}}, bom.SPDXNamespace("img"))
	require.NoError(t, err)
	const context = `"https://spdx.org/rdf/3.0.1/spdx-context.jsonld"`
	array := bytes.Replace(data, []byte(context), []byte("["+context+"]"), 1)
	require.NotEqual(t, data, array)
	for _, input := range [][]byte{
		array,
		[]byte(strings.Replace(baseSPDX, "{", `{"@context":{},`, 1)),
	} {
		assert.Equal(t, "spdx", bom.DetectFormat(input))
		_, err := bom.Read(input)
		require.NoError(t, err)
	}
	assert.Equal(t, "spdx", bom.DetectFormat([]byte(`{"@context":[{},`+context+`]}`)))
	assert.Empty(t, bom.DetectFormat([]byte(`{"@context":[{},"https://example.com/other"]}`)))
	assert.Equal(t, "cyclonedx", bom.DetectFormat([]byte(`{"@context":{},"bomFormat":"CycloneDX"}`)))
}

func TestIndexMergesAncestorMetadata(t *testing.T) {
	dir := t.TempDir()
	child := func(file, digest, ancestors string) bom.Child {
		raw := `{"bomFormat":"CycloneDX","specVersion":"1.6","version":1,"components":[
			{"type":"library","name":"fork","purl":"pkg:generic/fork@1","pedigree":{"ancestors":[` + ancestors + `]}}
		]}`
		return bom.Child{Descriptor: bom.Descriptor{Digest: digest}, SBOM: writeFile(t, dir, file, raw)}
	}
	doc, err := bom.ComposeIndex(bom.Index{
		Name: "image", Descriptor: bom.Descriptor{Digest: indexDigest},
		Children: []bom.Child{
			child("first.json", imageDigest, `
				{"type":"library","bom-ref":"upstream","name":"first","purl":"pkg:generic/common@1",
				 "pedigree":{"ancestors":[{"type":"library","bom-ref":"older","name":"a"}]}},
				{"type":"library","bom-ref":"local","name":"left","purl":"pkg:generic/left@1"}`),
			child("second.json", baseDigest, `
				{"type":"library","bom-ref":"other","name":"second","purl":"pkg:generic/common@1?repository_url=example.com",
				 "cpe":"cpe:/a:example:common:1","licenses":[{"license":{"id":"MIT"}}],
				 "pedigree":{"ancestors":[{"type":"library","bom-ref":"older","name":"b"}]}},
				{"type":"library","bom-ref":"local","name":"right","purl":"pkg:generic/right@1"}`),
		},
	})
	require.NoError(t, err)
	require.Len(t, doc.Components, 3, "two images and the shared fork")
	ancestors := doc.Components[2].Ancestors
	require.Len(t, ancestors, 3)
	assert.Equal(t, "pkg:generic/left@1", ancestors[1].Ref)
	assert.Equal(t, "pkg:generic/right@1", ancestors[2].Ref)
	common := ancestors[0]
	assert.Equal(t, "first", common.Name, "keep the first value where the children disagree")
	assert.Equal(t, []string{"cpe:/a:example:common:1"}, common.CPEs)
	assert.Equal(t, []bom.License{{Expression: "MIT"}}, common.Licenses)
	require.Len(t, common.Ancestors, 2)
	assert.NotEqual(t, common.Ancestors[0].Ref, common.Ancestors[1].Ref, "local references belong to different children")
}

func TestSPDXSharedAncestorHistory(t *testing.T) {
	upstream := bom.Component{Ref: "pkg:generic/common@1", PURL: "pkg:generic/common@1", Name: "common", Type: bom.TypeLibrary}
	richer := upstream
	richer.Ancestors = []bom.Component{{Ref: "older", Name: "older", Type: bom.TypeLibrary}}
	richer.Licenses = []bom.License{{Expression: "MIT"}, {Name: "Terms", Text: "Custom terms"}}
	doc := sourceDocument(
		bom.Component{Ref: "first", Name: "first", Type: bom.TypeLibrary, Ancestors: []bom.Component{upstream}},
		bom.Component{Ref: "second", Name: "second", Type: bom.TypeLibrary, Ancestors: []bom.Component{richer}},
	)
	data, err := bom.WriteSPDX(doc, bom.SPDXNamespace("image"))
	require.NoError(t, err)
	out, err := bom.Read(data)
	require.NoError(t, err)
	require.Len(t, out.Components, 2)
	require.Len(t, out.ExtractedLicenses, 1)
	assert.Equal(t, "Custom terms", out.ExtractedLicenses[0].Text)
	for _, fork := range out.Components {
		require.Len(t, fork.Ancestors, 1)
		a := fork.Ancestors[0]
		if fork.Name == "first" {
			assert.Empty(t, a.Ancestors)
			continue
		}
		require.Equal(t, "second", fork.Name)
		require.Len(t, a.Ancestors, 1)
		assert.Equal(t, "older", a.Ancestors[0].Name)
		assert.Equal(t, []bom.License{{Expression: "MIT"}, {Expression: out.ExtractedLicenses[0].ID}}, a.Licenses)
	}
}
