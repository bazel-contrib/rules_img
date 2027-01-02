package bom_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	spdx "github.com/spdx/tools-golang/spdx/v3/v3_0"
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
	var out spdx.Document
	require.NoError(t, json.Unmarshal(data, &out))
	require.NoError(t, out.Validate(false))
	assert.Equal(t, "3.0.1", out.CreationInfo.GetSpecVersion())
	return &out
}

func packageNamed(t *testing.T, doc *spdx.Document, name string) *spdx.Package {
	t.Helper()
	for _, p := range doc.Elements.Packages() {
		if p.GetName() == name {
			return p.(*spdx.Package)
		}
	}
	t.Fatalf("no package %q", name)
	return nil
}

func licenseExpressions(t *testing.T, doc *spdx.Document, name string, kind spdx.RelationshipType) []string {
	t.Helper()
	pkg := packageNamed(t, doc, name)
	var licenses []string
	for _, r := range doc.Elements.Relationships() {
		if r.GetType() == kind && r.GetFrom().GetID() == pkg.ID {
			for _, l := range r.GetTo() {
				licenses = append(licenses, l.(*spdx.LicenseExpression).LicenseExpression)
			}
		}
	}
	return licenses
}

func declaredLicense(t *testing.T, doc *spdx.Document, name string) string {
	t.Helper()
	expressions := licenseExpressions(t, doc, name, spdx.RelationshipType_HasDeclaredLicense)
	require.Len(t, expressions, 1)
	return expressions[0]
}

func TestSPDXImportChecksum(t *testing.T) {
	digest := strings.Repeat("ab", 28)
	raw := strings.NewReplacer("SHA1", "SHA224", "0123456789abcdef0123456789abcdef01234567", digest).Replace(baseSPDXLicenses)
	doc, err := bom.ComposeManifest(manifest(t, bom.BaseInherit, raw))
	require.NoError(t, err)
	data, err := bom.WriteSPDX(doc, bom.SPDXNamespace(imageRef))
	require.NoError(t, err)
	out := readSPDXOutput(t, data)
	require.Len(t, out.Imports, 1)
	methods := out.Imports[0].GetVerifiedUsing()
	require.Len(t, methods, 1)
	assert.Equal(t, spdx.HashAlgorithm_Sha224, methods[0].(*spdx.Hash).Algorithm)
	inherited, err := bom.Read(data)
	require.NoError(t, err)
	require.Len(t, inherited.ExternalDocuments, 1)
	assert.Equal(t, map[string]string{"SHA-224": digest}, inherited.ExternalDocuments[0].Hashes)
}

// Each child scopes its own DocumentRef even when both refer to the same
// external license document. Both names must still resolve in a nested index.
func TestIndexSharedLicenseDocument(t *testing.T) {
	dir := t.TempDir()
	child := func(name, digest, raw string) bom.Child {
		return bom.Child{Descriptor: bom.Descriptor{Digest: digest}, SBOM: writeFile(t, dir, name, raw)}
	}
	writeIndex := func(children ...bom.Child) []byte {
		t.Helper()
		doc, err := bom.ComposeIndex(bom.Index{
			Name: "index", Descriptor: bom.Descriptor{Digest: indexDigest}, Children: children,
		})
		require.NoError(t, err)
		data, err := bom.WriteSPDX(doc, bom.SPDXNamespace(doc.Primary.Ref))
		require.NoError(t, err)
		return data
	}
	other := strings.NewReplacer("debian-licenses", "other-licenses", "tzdata", "tzdata-alt").Replace(baseSPDXLicenses)
	data := writeIndex(child("a.json", imageDigest, baseSPDXLicenses), child("b.json", baseDigest, other))
	imported, err := bom.Read(data)
	require.NoError(t, err)
	require.Len(t, imported.ExternalDocuments, 2)
	assert.NotEqual(t, imported.ExternalDocuments[0].ID, imported.ExternalDocuments[1].ID)

	// Both prefixes also work with a single import for the shared URI.
	inner := readSPDXOutput(t, data)
	require.Len(t, inner.Imports, 2)
	inner.Imports = inner.Imports[:1]
	data, err = json.Marshal(inner)
	require.NoError(t, err)
	out := readSPDXOutput(t, writeIndex(child("inner.json", imageDigest, string(data))))
	namespaces := map[string]string{}
	for _, ns := range out.NamespaceMaps {
		namespaces[ns.GetPrefix()] = string(ns.GetNamespace())
	}
	for _, name := range []string{"tzdata", "tzdata-alt"} {
		prefix, license, ok := strings.Cut(declaredLicense(t, out, name), ":")
		require.True(t, ok)
		assert.Equal(t, "LicenseRef-notice", license)
		assert.Equal(t, "https://example.com/legal#", namespaces[prefix], "license of %s", name)
	}
	require.Len(t, out.Imports, 2)
	for _, entry := range out.Imports {
		assert.Equal(t, "https://example.com/legal", string(entry.GetExternalSpdxID()))
		require.Len(t, entry.GetVerifiedUsing(), 1)
	}
}

// An inherited package keeps what its authors declared and what was concluded,
// and a license of another document keeps pointing at that document.
func TestInheritedSPDXLicenses(t *testing.T) {
	doc, err := bom.ComposeManifest(manifest(t, bom.BaseInherit, baseSPDXLicenses))
	require.NoError(t, err)
	data, err := bom.WriteSPDX(doc, bom.SPDXNamespace(imageRef))
	require.NoError(t, err)
	out := readSPDXOutput(t, data)

	assert.Equal(t, "MIT", declaredLicense(t, out, "libc6"))
	assert.Equal(t, []string{"Apache-2.0"}, licenseExpressions(t, out, "libc6", spdx.RelationshipType_HasConcludedLicense))
	declared := declaredLicense(t, out, "tzdata")
	documentRef, license, ok := strings.Cut(declared, ":")
	require.True(t, ok, "license %q refers to another document", declared)
	assert.Equal(t, "LicenseRef-notice", license)
	require.Len(t, out.Imports, 1)
	assert.Equal(t, "https://example.com/legal", string(out.Imports[0].GetExternalSpdxID()))
	var uri string
	for _, ns := range out.NamespaceMaps {
		if ns.GetPrefix() == documentRef {
			uri = string(ns.GetNamespace())
		}
	}
	assert.Equal(t, "https://example.com/legal#", uri)
	inherited, err := bom.Read(data)
	require.NoError(t, err)
	require.Len(t, inherited.ExternalDocuments, 1)
	i := slices.IndexFunc(inherited.Components, func(c bom.Component) bool { return c.Name == "tzdata" })
	require.NotEqual(t, -1, i, "the imported SBOM should contain tzdata")
	require.Len(t, inherited.Components[i].Licenses, 1)
	assert.Equal(t, inherited.ExternalDocuments[0].ID+":LicenseRef-notice", inherited.Components[i].Licenses[0].Expression)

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
	for _, l := range out.Elements.CustomLicenses() {
		texts[strings.TrimPrefix(l.GetID(), out.ID+"#")] = l.GetText()
	}
	for _, name := range []string{"first", "second"} {
		assert.Equal(t, name, texts[declaredLicense(t, out, name)], "the license text of %s", name)
	}
}

// A license known only by its name (from CycloneDX) stays in SPDX.
func TestNamedLicenseInSPDX(t *testing.T) {
	b := bom.NewBuilder(bom.Component{Ref: "image", Name: "image"}, time.Time{})
	b.Add(bom.Component{Ref: "p", Name: "p", Licenses: []bom.License{{Name: "Some Custom License"}}})
	data, err := bom.WriteSPDX(b.Document(), bom.SPDXNamespace("image"))
	require.NoError(t, err)
	out := readSPDXOutput(t, data)
	declared := declaredLicense(t, out, "p")
	require.True(t, strings.HasPrefix(declared, "LicenseRef-"), declared)
	var names []string
	for _, l := range out.Elements.CustomLicenses() {
		if l.GetID() == out.ID+"#"+declared {
			names = append(names, l.GetName())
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
		return readSPDXOutput(t, data).ID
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

	assert.ElementsMatch(t, []string{"MIT", "BSD-3-Clause"}, licenseExpressions(t, out, "two", spdx.RelationshipType_HasDeclaredLicense))
	named := declaredLicense(t, out, "named")
	texts := map[string]string{}
	for _, l := range out.Elements.CustomLicenses() {
		texts[strings.TrimPrefix(l.GetID(), out.ID+"#")] = l.GetText()
	}
	assert.Equal(t, "You may.", texts[named])

	assert.Equal(t, []string{"NONE"}, licenseExpressions(t, out, "none", spdx.RelationshipType_HasConcludedLicense))
}

// Hashes CycloneDX has no algorithm for aren't written; a person stays a
// supplier who is a person.
func TestCycloneDXHashesAndSPDXSuppliers(t *testing.T) {
	b := bom.NewBuilder(bom.Component{Ref: "image", Name: "image"}, time.Time{})
	b.Add(bom.Component{Ref: "p", Name: "p", Supplier: bom.Agent{Name: "Jane Doe", Person: true}, Hashes: map[string]string{"SHA-224": strings.Repeat("a", 56), "SHA-256": strings.Repeat("b", 64)}})
	data, err := bom.WriteCycloneDX(b.Document(), "urn:uuid:00000000-0000-5000-8000-000000000000")
	require.NoError(t, err)
	for _, c := range *decodeCycloneDX(t, data).Components {
		require.NotNil(t, c.Hashes)
		require.Len(t, *c.Hashes, 1)
		assert.Equal(t, "SHA-256", string((*c.Hashes)[0].Algorithm))
	}
	data, err = bom.WriteSPDX(b.Document(), bom.SPDXNamespace("image"))
	require.NoError(t, err)
	pkg := packageNamed(t, readSPDXOutput(t, data), "p")
	require.Len(t, pkg.VerifiedUsing, 2)
	supplier := pkg.SuppliedBy
	require.NotNil(t, supplier)
	assert.IsType(t, &spdx.Person{}, supplier)
	assert.Equal(t, "Jane Doe", supplier.GetName())
}

// A custom WITH exception could not be expressed by the old SPDX writer.
// Keep both texts when an index incorporates its child's SPDX 3 SBOM.
func TestSPDXCustomExceptionInIndex(t *testing.T) {
	dir := t.TempDir()
	input := manifest(t, bom.BaseIgnore, "")
	input.Graph = bazelGraph(t, dir)
	text := writeFile(t, dir, "license.txt", "Package terms")
	addition := writeFile(t, dir, "exception.txt", "An exception")
	textJSON, err := json.Marshal(text)
	require.NoError(t, err)
	additionJSON, err := json.Marshal(addition)
	require.NoError(t, err)
	writeFile(t, dir, "license.json", `{"expression":{"operator":"WITH","operands":[{"kind":{"identifier":"LicenseRef-terms","text":`+string(textJSON)+`}}],"exception":{"identifier":"AdditionRef-exception","text":`+string(additionJSON)+`}}}`)
	child, err := bom.ComposeManifest(input)
	require.NoError(t, err)
	data, err := bom.WriteSPDX(child, bom.SPDXNamespace(child.Primary.Ref))
	require.NoError(t, err)
	childDoc := readSPDXOutput(t, data)
	require.Equal(t, "LicenseRef-terms WITH AdditionRef-exception", declaredLicense(t, childDoc, "github.com/example/module"))
	index, err := bom.ComposeIndex(bom.Index{
		Name: "app/index", Descriptor: bom.Descriptor{Digest: baseDigest},
		Children: []bom.Child{{Descriptor: input.Descriptor, SBOM: writeFile(t, dir, "child.spdx.json", string(data))}},
	})
	require.NoError(t, err)
	data, err = bom.WriteSPDX(index, bom.SPDXNamespace(index.Primary.Ref))
	require.NoError(t, err)
	out := readSPDXOutput(t, data)
	require.Len(t, out.Elements.CustomLicenses(), 1)
	require.Len(t, out.Elements.CustomLicenseAdditions(), 1)
	license := out.Elements.CustomLicenses()[0]
	exception := out.Elements.CustomLicenseAdditions()[0]
	assert.Equal(t, "Package terms", license.GetText())
	assert.Equal(t, "An exception", exception.GetAdditionText())
	assert.Equal(t, strings.TrimPrefix(license.GetID(), out.ID+"#")+" WITH "+strings.TrimPrefix(exception.GetID(), out.ID+"#"), declaredLicense(t, out, "github.com/example/module"))
}

func TestCycloneDXCustomLicenseText(t *testing.T) {
	dir := t.TempDir()
	input := manifest(t, bom.BaseIgnore, "")
	input.Graph = bazelGraph(t, dir)
	text, err := json.Marshal(writeFile(t, dir, "terms.txt", "Package-specific terms"))
	require.NoError(t, err)
	writeFile(t, dir, "license.json", `{"expression":{"kind":{"identifier":"LicenseRef-terms","text":`+string(text)+`}}}`)
	doc, err := bom.ComposeManifest(input)
	require.NoError(t, err)
	data, err := bom.WriteCycloneDX(doc, bom.CycloneDXSerial(doc.Primary.Ref))
	require.NoError(t, err)
	module := components(decodeCycloneDX(t, data))["pkg:golang/github.com/example/module@v1.2.3"]
	require.NotNil(t, module.Licenses)
	require.Len(t, *module.Licenses, 1)
	license := (*module.Licenses)[0].License
	require.NotNil(t, license)
	require.NotNil(t, license.Text)
	assert.Equal(t, "Package-specific terms", license.Text.Content)
}

func TestCustomLicenseURIs(t *testing.T) {
	dir := t.TempDir()
	input := manifest(t, bom.BaseIgnore, "")
	input.Graph = bazelGraph(t, dir)
	const terms = "SPDXRef:Image is literal text here."
	text, err := json.Marshal(writeFile(t, dir, "terms.txt", terms))
	require.NoError(t, err)
	writeFile(t, dir, "license.json", `{"expression":{"kind":{"identifier":"LicenseRef-house","name":"House","text":`+string(text)+`},"or_later":true}}`)
	child, err := bom.ComposeManifest(input)
	require.NoError(t, err)
	data, err := bom.WriteSPDX(child, bom.SPDXNamespace(child.Primary.Ref))
	require.NoError(t, err)
	pushed, err := bom.SetDestination(data, "spdx", ghcr, imageDigest, "app/image")
	require.NoError(t, err)

	const local = "LicenseRef-house-or-later"
	for _, raw := range [][]byte{data, pushed} {
		doc := readSPDXOutput(t, raw)
		require.Len(t, doc.Elements.CustomLicenses(), 1)
		custom := doc.Elements.CustomLicenses()[0]
		assert.Equal(t, doc.ID+"#"+local, custom.GetID())
		assert.Equal(t, terms, custom.GetText())
		require.Len(t, doc.Elements.LicenseExpressions(), 1)
		expr := doc.Elements.LicenseExpressions()[0]
		assert.Equal(t, local, expr.GetLicenseExpression())
		require.Len(t, expr.GetCustomIdToUris(), 1)
		entry := expr.GetCustomIdToUris()[0]
		assert.Equal(t, local, entry.GetKey())
		assert.Equal(t, custom.GetID(), entry.GetValue())
	}

	// The expression token can differ from the URI of its definition. The
	// dictionary is authoritative, including for a URI with no LicenseRef.
	uri := readSPDXOutput(t, pushed).ID + "#" + local
	for _, id := range []string{uri, "SPDXRef:" + local, "https://example.com/licenses/42"} {
		t.Run(id, func(t *testing.T) {
			aliased := strings.ReplaceAll(string(pushed), uri, id)
			imported, err := bom.Read([]byte(aliased))
			require.NoError(t, err)
			require.Len(t, imported.ExtractedLicenses, 1)
			doc := bom.Document{Primary: imported.Described[0], Components: imported.Components, ExtractedLicenses: imported.ExtractedLicenses}
			data, err := bom.WriteCycloneDX(doc, bom.CycloneDXSerial(doc.Primary.Ref))
			require.NoError(t, err)
			module := components(decodeCycloneDX(t, data))["pkg:golang/github.com/example/module@v1.2.3"]
			require.NotNil(t, module.Licenses)
			require.Len(t, *module.Licenses, 1)
			license := (*module.Licenses)[0].License
			require.NotNil(t, license)
			assert.Equal(t, "House", license.Name)
			require.NotNil(t, license.Text)
			assert.Equal(t, terms, license.Text.Content)
		})
	}
}

func TestSPDX3ImportedElements(t *testing.T) {
	const base = `{
		"@context":"https://spdx.org/rdf/3.0.1/spdx-context.jsonld",
		"@graph":[
			{"type":"SpdxDocument","spdxId":"https://example.com/doc",
			 "dataLicense":"https://spdx.org/licenses/CC0-1.0",
			 "rootElement":["https://example.com/image"],
			 "import":[
				{"type":"ExternalMap","externalSpdxId":"https://other.example/supplier"},
				{"type":"ExternalMap","externalSpdxId":"https://other.example/dep"},
				{"type":"ExternalMap","externalSpdxId":"https://other.example/license","locationHint":"https://other.example/doc"}
			 ]},
			{"type":"software_Package","spdxId":"https://example.com/image","name":"image","originatedBy":["https://other.example/supplier"]},
			{"type":"software_Package","spdxId":"https://example.com/lib","name":"lib","suppliedBy":"https://other.example/supplier"},
			{"type":"Relationship","spdxId":"https://example.com/contains","relationshipType":"contains",
			 "from":"https://example.com/image","to":["https://example.com/lib"]},
			{"type":"Relationship","spdxId":"https://example.com/dependency","relationshipType":"dependsOn",
			 "from":"https://example.com/lib","to":["https://other.example/dep"]},
			{"type":"Relationship","spdxId":"https://example.com/terms","relationshipType":"hasDeclaredLicense",
			 "from":"https://example.com/lib","to":["https://other.example/license"]}
		]
	}`
	for _, target := range []string{"supplier", "dep", "license"} {
		t.Run("undeclared-"+target, func(t *testing.T) {
			raw := strings.Replace(base, `"externalSpdxId":"https://other.example/`+target+`"`, `"externalSpdxId":"https://other.example/unused"`, 1)
			_, err := bom.Read([]byte(raw))
			require.ErrorContains(t, err, "https://other.example/"+target)
		})
	}
	imported, err := bom.Read([]byte(base))
	require.NoError(t, err)
	require.Len(t, imported.Components, 1, "an import is not a local package")
	require.Len(t, imported.Described, 1)
	assert.Equal(t, []string{imported.Components[0].Ref}, imported.Dependencies[imported.Described[0].Ref])
	require.Len(t, imported.ExternalDocuments, 3)
	require.Empty(t, imported.ExtractedLicenses)
	require.Len(t, imported.Components[0].Licenses, 1)
	assert.Equal(t, "https://other.example/supplier", imported.Components[0].Supplier.ExternalID)
	assert.Equal(t, []string{"https://other.example/dep"}, imported.Components[0].ExternalDependencies)

	// A local definition takes precedence even when another import still
	// needs a placeholder in the same graph.
	local := strings.Replace(base, `"@graph":[`, `"@graph":[
		{"type":"Organization","spdxId":"https://other.example/supplier","name":"Vendor"},`, 1)
	defined, err := bom.Read([]byte(local))
	require.NoError(t, err)
	require.Len(t, defined.Components, 1)
	assert.Equal(t, bom.Agent{Name: "Vendor"}, defined.Components[0].Supplier)

	doc, err := bom.ComposeManifest(manifest(t, bom.BaseInherit, base))
	require.NoError(t, err)
	data, err := bom.WriteSPDX(doc, bom.SPDXNamespace(imageRef))
	require.NoError(t, err)
	data, err = bom.SetDestination(data, "spdx", ghcr, imageDigest, "image")
	require.NoError(t, err)
	again, err := bom.Read(data)
	require.NoError(t, err)
	require.Len(t, again.ExternalDocuments, 3)
	i := slices.IndexFunc(again.Components, func(c bom.Component) bool { return c.Name == "lib" })
	require.NotEqual(t, -1, i)
	require.Len(t, again.Components[i].Licenses, 1)
	ext := slices.IndexFunc(again.ExternalDocuments, func(d bom.ExternalDocument) bool { return d.URI == "https://other.example/license" })
	require.NotEqual(t, -1, ext)
	assert.Equal(t, "https://other.example/doc", again.ExternalDocuments[ext].LocationHint)
	assert.Equal(t, again.ExternalDocuments[ext].ID, again.Components[i].Licenses[0].Expression)
	assert.Equal(t, "https://other.example/supplier", again.Components[i].Supplier.ExternalID)
	assert.Equal(t, []string{"https://other.example/dep"}, again.Components[i].ExternalDependencies)
	assert.True(t, slices.ContainsFunc(again.Components, func(c bom.Component) bool {
		return c.Originator.ExternalID == "https://other.example/supplier"
	}))
}

// An SPDX 3 import can refer directly to a license element. The dictionary
// maps the expression token to that element, even if a local license has
// the same name.
func TestIndexPreservesImportedLicenseElement(t *testing.T) {
	const target = "https://example.com/other#LicenseRef-terms"
	const location = "https://example.com/artifacts/other.spdx.json"
	hash := strings.Repeat("3", 64)
	d := spdx.NewDocument(spdx.ProfileIdentifierType_Software, "child", &spdx.SoftwareAgent{ID: "agent", Name: "creator"}, nil)
	d.ID = "https://example.com/child"
	d.ProfileConformances = append(d.ProfileConformances, spdx.ProfileIdentifierType_SimpleLicensing, spdx.ProfileIdentifierType_ExpandedLicensing)
	d.Imports = spdx.ExternalMapList{&spdx.ExternalMap{
		ExternalSpdxID: target, LocationHint: location,
		VerifiedUsing: spdx.IntegrityMethodList{&spdx.Hash{Algorithm: spdx.HashAlgorithm_Sha3_256, Value: hash}},
	}}
	image := &spdx.Package{ID: "image", Name: "child", PrimaryPurpose: spdx.SoftwarePurpose_Container}
	pkg := &spdx.Package{ID: "pkg", Name: "library", PackageURL: "pkg:generic/library@1"}
	local := &spdx.CustomLicense{ID: "LicenseRef-terms", Name: "local terms", Text: "local license text"}
	expr := &spdx.LicenseExpression{
		ID: "license", LicenseExpression: "LicenseRef-local AND LicenseRef-terms",
		CustomIdToUris: spdx.DictionaryEntryList{
			&spdx.DictionaryEntry{Key: "LicenseRef-local", Value: "SPDXRef:LicenseRef-terms"},
			&spdx.DictionaryEntry{Key: "LicenseRef-terms", Value: target},
		},
	}
	d.RootElements = spdx.ElementList{&spdx.SBOM{
		ID: "sbom", RootElements: spdx.ElementList{image}, SbomTypes: []spdx.SbomType{spdx.SbomType_Build},
		Elements: spdx.ElementList{image, pkg, local, expr, &spdx.Relationship{
			ID: "rel", Type: spdx.RelationshipType_HasDeclaredLicense, From: pkg, To: spdx.ElementList{expr},
		}},
	}}
	child, err := json.Marshal(d)
	require.NoError(t, err)
	readSPDXOutput(t, child)
	index, err := bom.ComposeIndex(bom.Index{
		Name: "index", Descriptor: bom.Descriptor{Digest: indexDigest},
		Children: []bom.Child{{Descriptor: bom.Descriptor{Digest: imageDigest}, SBOM: writeFile(t, t.TempDir(), "child.json", string(child))}},
	})
	require.NoError(t, err)
	data, err := bom.WriteSPDX(index, bom.SPDXNamespace(index.Primary.Ref))
	require.NoError(t, err)
	data, err = bom.SetDestination(data, "spdx", ghcr, indexDigest, "index")
	require.NoError(t, err)
	out := readSPDXOutput(t, data)
	require.Len(t, out.Imports, 1)
	ext := out.Imports[0]
	assert.Equal(t, target, string(ext.GetExternalSpdxID()))
	assert.Equal(t, location, string(ext.GetLocationHint()))
	require.Len(t, ext.GetVerifiedUsing(), 1)
	checksum := ext.GetVerifiedUsing()[0].(*spdx.Hash)
	assert.Equal(t, spdx.HashAlgorithm_Sha3_256, checksum.Algorithm)
	assert.Equal(t, hash, checksum.Value)
	require.Len(t, out.Elements.CustomLicenses(), 1)
	require.Len(t, out.Elements.LicenseExpressions(), 1)
	license := out.Elements.LicenseExpressions()[0]
	refs := strings.Split(license.GetLicenseExpression(), " AND ")
	require.Len(t, refs, 2)
	assert.NotEqual(t, refs[0], refs[1])
	uris := map[string]string{}
	for _, entry := range license.GetCustomIdToUris() {
		uris[entry.GetKey()] = entry.GetValue()
	}
	assert.Equal(t, out.Elements.CustomLicenses()[0].GetID(), uris[refs[0]])
	assert.Equal(t, target, uris[refs[1]])
}
