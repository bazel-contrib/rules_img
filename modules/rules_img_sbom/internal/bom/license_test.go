package bom_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	spdxjson "github.com/spdx/tools-golang/json"
	"github.com/spdx/tools-golang/spdx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bazel-contrib/rules_img_sbom/internal/bom"
)

// baseSPDXLicenses declares one license of libc6 and concludes another, and
// licenses tzdata under a license of another document.
const baseSPDXLicenses = `{
  "spdxVersion": "SPDX-2.3",
  "SPDXID": "SPDXRef-DOCUMENT",
  "name": "debian",
  "documentNamespace": "https://example.com/spdxdocs/debian-licenses",
  "creationInfo": {"created": "2026-01-01T00:00:00Z", "creators": ["Tool: example"]},
  "externalDocumentRefs": [{"externalDocumentId": "DocumentRef-legal", "spdxDocument": "https://example.com/legal", "checksum": {"algorithm": "SHA1", "checksumValue": "0123456789abcdef0123456789abcdef01234567"}}],
  "packages": [
    {"SPDXID": "SPDXRef-Image", "name": "debian", "versionInfo": "12", "downloadLocation": "NOASSERTION", "primaryPackagePurpose": "CONTAINER"},
    {"SPDXID": "SPDXRef-libc6", "name": "libc6", "versionInfo": "2.36-9", "downloadLocation": "NOASSERTION",
     "licenseDeclared": "MIT", "licenseConcluded": "Apache-2.0",
     "externalRefs": [{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": "pkg:deb/debian/libc6@2.36-9?arch=amd64"}]},
    {"SPDXID": "SPDXRef-tzdata", "name": "tzdata", "versionInfo": "2026a", "downloadLocation": "NOASSERTION",
     "licenseDeclared": "DocumentRef-legal:LicenseRef-notice",
     "externalRefs": [{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": "pkg:deb/debian/tzdata@2026a"}]}
  ],
  "relationships": [
    {"spdxElementId": "SPDXRef-DOCUMENT", "relationshipType": "DESCRIBES", "relatedSpdxElement": "SPDXRef-Image"},
    {"spdxElementId": "SPDXRef-Image", "relationshipType": "CONTAINS", "relatedSpdxElement": "SPDXRef-libc6"},
    {"spdxElementId": "SPDXRef-Image", "relationshipType": "CONTAINS", "relatedSpdxElement": "SPDXRef-tzdata"}
  ]
}`

func readSPDXOutput(t *testing.T, data []byte) *spdx.Document {
	t.Helper()
	out, err := spdxjson.Read(bytes.NewReader(data))
	require.NoError(t, err)
	return out
}

func packageNamed(t *testing.T, doc *spdx.Document, name string) *spdx.Package {
	t.Helper()
	for _, p := range doc.Packages {
		if p.PackageName == name {
			return p
		}
	}
	t.Fatalf("no package %q", name)
	return nil
}

// An inherited package keeps what its authors declared and what was concluded,
// and a license of another document keeps pointing at that document.
func TestInheritedSPDXLicenses(t *testing.T) {
	doc, err := bom.ComposeManifest(manifest(t, bom.BaseInherit, baseSPDXLicenses))
	require.NoError(t, err)
	data, err := bom.WriteSPDX(doc, bom.SPDXNamespace(imageRef))
	require.NoError(t, err)
	out := readSPDXOutput(t, data)

	libc := packageNamed(t, out, "libc6")
	assert.Equal(t, "MIT", libc.PackageLicenseDeclared)
	assert.Equal(t, "Apache-2.0", libc.PackageLicenseConcluded)

	tzdata := packageNamed(t, out, "tzdata")
	documentRef, license, ok := strings.Cut(tzdata.PackageLicenseDeclared, ":")
	require.True(t, ok, "licenseDeclared %q refers to another document", tzdata.PackageLicenseDeclared)
	assert.True(t, strings.HasSuffix(license, "LicenseRef-notice"), license)
	var uris []string
	for _, external := range out.ExternalDocumentReferences {
		if "DocumentRef-"+string(external.DocumentRefID) == documentRef {
			uris = append(uris, external.URI)
		}
	}
	assert.Equal(t, []string{"https://example.com/legal"}, uris, "the document %s is defined", documentRef)

	// CycloneDX shows the concluded license.
	data, err = bom.WriteCycloneDX(doc, "urn:uuid:00000000-0000-5000-8000-000000000000")
	require.NoError(t, err)
	component := components(decodeCycloneDX(t, data))["pkg:deb/debian/libc6@2.36-9?arch=amd64"]
	require.NotNil(t, component.Licenses)
	require.Len(t, *component.Licenses, 1)
	assert.Equal(t, "Apache-2.0", (*component.Licenses)[0].License.ID)
}

// Two inherited documents may use the same LicenseRef for different texts: each
// package keeps pointing at its own text.
func TestInheritedLicenseRefsStayApart(t *testing.T) {
	document := func(namespace, text string) string {
		return `{
  "spdxVersion": "SPDX-2.3", "SPDXID": "SPDXRef-DOCUMENT", "name": "base", "documentNamespace": "` + namespace + `",
  "creationInfo": {"created": "2026-01-01T00:00:00Z", "creators": ["Tool: example"]},
  "packages": [
    {"SPDXID": "SPDXRef-Image", "name": "base", "downloadLocation": "NOASSERTION", "primaryPackagePurpose": "CONTAINER"},
    {"SPDXID": "SPDXRef-p", "name": "` + text + `", "versionInfo": "1", "downloadLocation": "NOASSERTION", "licenseDeclared": "LicenseRef-local",
     "externalRefs": [{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": "pkg:generic/` + text + `@1"}]}
  ],
  "hasExtractedLicensingInfos": [{"licenseId": "LicenseRef-local", "name": "local", "extractedText": "` + text + `"}],
  "relationships": [{"spdxElementId": "SPDXRef-DOCUMENT", "relationshipType": "DESCRIBES", "relatedSpdxElement": "SPDXRef-Image"}]
}`
	}
	b := bom.NewBuilder(bom.Component{Ref: "image", Name: "image"}, time.Time{})
	for _, d := range []string{document("https://example.com/a", "first"), document("https://example.com/b", "second")} {
		imported, err := bom.Read([]byte(d))
		require.NoError(t, err)
		for _, c := range imported.Components {
			b.Merge(c)
		}
		b.AddExtractedLicenses(imported.ExtractedLicenses)
	}
	data, err := bom.WriteSPDX(b.Document(), bom.SPDXNamespace("image"))
	require.NoError(t, err)
	out := readSPDXOutput(t, data)
	texts := map[string]string{}
	for _, l := range out.OtherLicenses {
		texts[l.LicenseIdentifier] = l.ExtractedText
	}
	for _, name := range []string{"first", "second"} {
		assert.Equal(t, name, texts[packageNamed(t, out, name).PackageLicenseDeclared], "the license text of %s", name)
	}
}

// A license known only by its name (from CycloneDX) stays in SPDX.
func TestNamedLicenseInSPDX(t *testing.T) {
	b := bom.NewBuilder(bom.Component{Ref: "image", Name: "image"}, time.Time{})
	b.Add(bom.Component{Ref: "p", Name: "p", Licenses: []bom.License{{Name: "Some Custom License"}}})
	data, err := bom.WriteSPDX(b.Document(), bom.SPDXNamespace("image"))
	require.NoError(t, err)
	out := readSPDXOutput(t, data)
	declared := packageNamed(t, out, "p").PackageLicenseDeclared
	require.True(t, strings.HasPrefix(declared, "LicenseRef-"), declared)
	var names []string
	for _, l := range out.OtherLicenses {
		if l.LicenseIdentifier == declared {
			names = append(names, l.LicenseName)
		}
	}
	assert.Equal(t, []string{"Some Custom License"}, names)
}

// Documents that say different things have different namespaces; the same
// document has the same one.
func TestSPDXNamespaceFollowsContent(t *testing.T) {
	write := func(packages ...string) string {
		b := bom.NewBuilder(bom.Component{Ref: "image", Name: "image"}, time.Time{})
		for _, p := range packages {
			b.Add(bom.Component{Ref: p, Name: p})
		}
		data, err := bom.WriteSPDX(b.Document(), bom.SPDXNamespace("image"))
		require.NoError(t, err)
		return readSPDXOutput(t, data).DocumentNamespace
	}
	assert.Equal(t, write("a"), write("a"))
	assert.NotEqual(t, write("a"), write("a", "b"))
	assert.True(t, strings.HasPrefix(write("a"), bom.SPDXNamespace("image")))
}

// CycloneDX's license IDs are the SPDX list's: a custom LicenseRef the
// document defines is a named license there, with its text.
func TestCycloneDXLicenseIDsAreListed(t *testing.T) {
	doc, err := bom.ComposeManifest(manifest(t, bom.BaseInherit, baseSPDX))
	require.NoError(t, err)
	data, err := bom.WriteCycloneDX(doc, "urn:uuid:00000000-0000-5000-8000-000000000000")
	require.NoError(t, err)
	found := false
	for _, c := range *decodeCycloneDX(t, data).Components {
		if c.Licenses == nil {
			continue
		}
		for _, choice := range *c.Licenses {
			if choice.License != nil {
				assert.False(t, strings.HasPrefix(choice.License.ID, "LicenseRef-") || strings.HasPrefix(choice.License.ID, "DocumentRef-"), "license id %q of %s", choice.License.ID, c.Name)
			}
			if choice.License != nil && choice.License.Name == "libc extra" && choice.License.Text != nil && choice.License.Text.Content == "some text" {
				found = true
			}
		}
	}
	assert.True(t, found, "the custom license is named, with its text")
}

// Several licenses without an expression that combines them aren't made into
// one; a named license keeps its text; NONE stays an assertion.
func TestSPDXLicenseStatements(t *testing.T) {
	b := bom.NewBuilder(bom.Component{Ref: "image", Name: "image"}, time.Time{})
	b.Add(bom.Component{Ref: "two", Name: "two", Licenses: []bom.License{{Expression: "MIT"}, {Expression: "BSD-3-Clause"}}})
	b.Add(bom.Component{Ref: "named", Name: "named", Licenses: []bom.License{{Name: "House License", Text: "You may."}}})
	b.Add(bom.Component{Ref: "none", Name: "none", Licenses: []bom.License{{Expression: "MIT"}, {Expression: "NONE", Concluded: true}}})
	data, err := bom.WriteSPDX(b.Document(), bom.SPDXNamespace("image"))
	require.NoError(t, err)
	out := readSPDXOutput(t, data)

	two := packageNamed(t, out, "two")
	assert.Equal(t, "NOASSERTION", two.PackageLicenseDeclared)
	assert.Contains(t, two.PackageLicenseComments, "MIT")
	assert.Contains(t, two.PackageLicenseComments, "BSD-3-Clause")

	named := packageNamed(t, out, "named").PackageLicenseDeclared
	texts := map[string]string{}
	for _, l := range out.OtherLicenses {
		texts[l.LicenseIdentifier] = l.ExtractedText
	}
	assert.Equal(t, "You may.", texts[named])

	assert.Equal(t, "NONE", packageNamed(t, out, "none").PackageLicenseConcluded)
}

// Hashes CycloneDX has no algorithm for aren't written; a person stays a
// supplier who is a person.
func TestCycloneDXHashesAndSPDXSuppliers(t *testing.T) {
	b := bom.NewBuilder(bom.Component{Ref: "image", Name: "image"}, time.Time{})
	b.Add(bom.Component{Ref: "p", Name: "p", Supplier: "Person: Jane Doe", Hashes: map[string]string{"SHA224": strings.Repeat("a", 56), "SHA-256": strings.Repeat("b", 64)}})
	data, err := bom.WriteCycloneDX(b.Document(), "urn:uuid:00000000-0000-5000-8000-000000000000")
	require.NoError(t, err)
	for _, c := range *decodeCycloneDX(t, data).Components {
		require.NotNil(t, c.Hashes)
		require.Len(t, *c.Hashes, 1)
		assert.Equal(t, "SHA-256", string((*c.Hashes)[0].Algorithm))
	}
	data, err = bom.WriteSPDX(b.Document(), bom.SPDXNamespace("image"))
	require.NoError(t, err)
	supplier := packageNamed(t, readSPDXOutput(t, data), "p").PackageSupplier
	require.NotNil(t, supplier)
	assert.Equal(t, "Person", supplier.SupplierType)
	assert.Equal(t, "Jane Doe", supplier.Supplier)
}
