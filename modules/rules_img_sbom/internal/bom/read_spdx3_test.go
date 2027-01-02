package bom

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	spdx "github.com/spdx/tools-golang/spdx/v3/v3_0"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEmbeddedSPDX3Inventory(t *testing.T) {
	const context = `"@context":"https://spdx.org/rdf/3.0.1/spdx-context.jsonld"`
	const info = `{"type":"CreationInfo","specVersion":"3.0.1",
		"created":"2026-01-01T00:00:00Z","createdBy":["https://example.com/creator"]}`
	const document = `
		"type":"SpdxDocument","spdxId":"https://example.com/doc","creationInfo":` + info + `,
		"profileConformance":["core","software"],
		"rootElement":["https://example.com/sbom"],
		"element":[
			{"type":"SoftwareAgent","spdxId":"https://example.com/creator","name":"creator","creationInfo":` + info + `},
			{"type":"software_Sbom","spdxId":"https://example.com/sbom","creationInfo":` + info + `,"software_sbomType":["build"],
			 "rootElement":[{"type":"software_Package","spdxId":"https://example.com/image","name":"image","creationInfo":` + info + `}],
			 "element":[
				{"type":"software_Package","spdxId":"https://example.com/lib","name":"lib","creationInfo":` + info + `},
				{"type":"Relationship","spdxId":"https://example.com/dep","relationshipType":"dependsOn",
				 "from":"https://example.com/image","to":["https://example.com/lib"],"creationInfo":` + info + `}
			 ]},
			"https://example.com/dep",
			{"type":"software_Package","spdxId":"https://example.com/extra","name":"extra","creationInfo":` + info + `}
		]`
	for name, data := range map[string]string{
		"graph":      "{" + context + `,"@graph":[{` + document + "}]}",
		"standalone": "{" + context + "," + document + "}",
	} {
		t.Run(name, func(t *testing.T) {
			out, err := Read([]byte(data))
			require.NoError(t, err)
			require.Len(t, out.Described, 1)
			assert.Equal(t, "image", out.Described[0].Name)
			require.Len(t, out.Components, 2)
			assert.Equal(t, "extra", out.Components[0].Name)
			assert.Equal(t, "lib", out.Components[1].Name)
			assert.Equal(t, []string{out.Components[1].Ref}, out.Dependencies[out.Described[0].Ref])
		})
	}
}

func TestSPDX3ListedLicenseReferences(t *testing.T) {
	const context = `"@context":"https://spdx.org/rdf/3.0.1/spdx-context.jsonld"`
	const document = `"type":"SpdxDocument","spdxId":"https://example.com/doc",
		"dataLicense":"https://spdx.org/licenses/CC0-1.0",
		"element":[
			{"type":"software_Package","spdxId":"https://example.com/lib","name":"lib"},
			{"type":"Relationship","spdxId":"https://example.com/declared","relationshipType":"hasDeclaredLicense",
			 "from":"https://example.com/lib","to":["https://spdx.org/licenses/MIT"]}
		]`
	for name, data := range map[string]string{
		"graph":      "{" + context + `,"@graph":[{` + document + "}]}",
		"standalone": "{" + context + "," + document + "}",
	} {
		t.Run(name, func(t *testing.T) {
			out, err := Read([]byte(data))
			require.NoError(t, err)
			require.Len(t, out.Components, 1)
			assert.Equal(t, "lib", out.Components[0].Name)
			assert.Equal(t, []License{{Expression: "MIT"}}, out.Components[0].Licenses)
		})
	}
	const standalone = "{" + context + "," + document + "}"
	with := strings.Replace(standalone, `"https://spdx.org/licenses/MIT"`, `{
		"type":"expandedlicensing_WithAdditionOperator","spdxId":"https://example.com/with",
		"expandedlicensing_subjectExtendableLicense":"https://spdx.org/licenses/GPL-2.0-only",
		"expandedlicensing_subjectAddition":"https://spdx.org/licenses/Classpath-exception-2.0"}`, 1)
	out, err := Read([]byte(with))
	require.NoError(t, err)
	require.Len(t, out.Components, 1)
	assert.Equal(t, []License{{Expression: "GPL-2.0-only WITH Classpath-exception-2.0"}}, out.Components[0].Licenses)

	// A bare data license must not replace a license supplied in the graph.
	const explicit = "{" + context + `,"@graph":[{` + document + `},
		{"type":"expandedlicensing_ListedLicense","spdxId":"https://spdx.org/licenses/MIT","name":"MIT License"}]}`
	_, elements, _, err := spdxGraph([]byte(explicit))
	require.NoError(t, err)
	licenses := elements.ListedLicenses()
	require.Len(t, licenses, 1)
	assert.Equal(t, "MIT License", licenses[0].GetName())

	_, err = Read([]byte(strings.Replace(standalone, "https://spdx.org/licenses/MIT", "https://example.com/missing", 1)))
	require.ErrorContains(t, err, "https://example.com/missing")
}

func TestSPDXPackageRoles(t *testing.T) {
	const purl = "pkg:generic/installed@1"
	identifier := &spdx.ExternalIdentifier{Type: spdx.ExternalIdentifierType_PackageURL, Identifier: purl}
	pkg := &spdx.Package{ID: "installed", Name: "installed", ExternalIdentifiers: spdx.ExternalIdentifierList{identifier}}
	parent := &spdx.Package{ID: "upstream", Name: "upstream", PackageURL: "pkg:generic/upstream@1", ExternalIdentifiers: spdx.ExternalIdentifierList{identifier}}
	patch := &spdx.Package{
		ID: "patch", Name: "patch", Description: "fix", Comment: "backport",
		DownloadLocation: "https://example.com/fix.patch", PrimaryPurpose: spdx.SoftwarePurpose_Patch,
		VerifiedUsing: spdxHashes(map[string]string{"SHA-256": strings.Repeat("a", 64)}),
	}
	image := &spdx.Package{ID: "image", Name: "image", PrimaryPurpose: spdx.SoftwarePurpose_Container}
	dependency := &spdx.Relationship{ID: "dep", Type: spdx.RelationshipType_DependsOn, From: image, To: spdx.ElementList{pkg}}
	d := spdx.NewDocument(spdx.ProfileIdentifierType_Software, "test", &spdx.SoftwareAgent{ID: "agent", Name: "creator"}, &spdx.Tool{ID: "tool", Name: "tool"})
	d.ID = "https://example.com/sbom"
	sbom := &spdx.SBOM{ID: "sbom", RootElements: spdx.ElementList{image}, SbomTypes: []spdx.SbomType{spdx.SbomType_Build}}
	d.RootElements = spdx.ElementList{sbom}
	sbom.Elements = spdx.ElementList{
		image, pkg, parent, patch, dependency,
		&spdx.Relationship{ID: "ancestor", Type: spdx.RelationshipType_AncestorOf, From: parent, To: spdx.ElementList{pkg}},
		&spdx.Relationship{ID: "patched", Type: spdx.RelationshipType_PatchedBy, From: pkg, To: spdx.ElementList{patch}},
	}
	read := func() *Imported {
		data, err := json.Marshal(d)
		require.NoError(t, err)
		imported, err := Read(data)
		require.NoError(t, err)
		return imported
	}
	out := read()
	require.Len(t, out.Components, 1)
	c := out.Components[0]
	assert.Equal(t, purl, c.PURL)
	assert.Equal(t, purl, c.Ref)
	require.Len(t, c.Ancestors, 1)
	assert.Equal(t, "pkg:generic/upstream@1", c.Ancestors[0].PURL, "the direct package URL takes precedence")
	assert.Equal(t, []Patch{{
		Name: "patch", Description: "fix", Comment: "backport", URL: "https://example.com/fix.patch",
		Hashes: map[string]string{"SHA-256": strings.Repeat("a", 64)},
	}}, c.Patches)

	dependency.To = append(dependency.To, parent, patch)
	parent.VerifiedUsing = spdxHashes(map[string]string{"SHA-256": strings.Repeat("b", 64)})
	sbom.Elements = append(sbom.Elements, &spdx.Relationship{ID: "descendant", Type: spdx.RelationshipType_DescendantOf, From: pkg, To: spdx.ElementList{parent}})
	out = read()
	require.Len(t, out.Components, 3, "a dependency can also serve as an ancestor or patch")
	i := slices.IndexFunc(out.Components, func(c Component) bool { return c.PURL == purl })
	require.NotEqual(t, -1, i)
	require.Len(t, out.Components[i].Ancestors, 1, "inverse relationships describe a single edge")

	// Another child of an index adds a hash to the installed parent.
	// The first child's history must remain a snapshot.
	b := NewBuilder(out.Described[0], time.Time{})
	for _, c := range out.Components {
		b.Merge(c)
	}
	upstream := string(parent.PackageURL)
	b.Merge(Component{Ref: upstream, PURL: upstream, Hashes: map[string]string{"SHA-512": strings.Repeat("c", 128)}})
	require.Len(t, b.Component(upstream).Hashes, 2)
	assert.Equal(t, map[string]string{"SHA-256": strings.Repeat("b", 64)}, b.Component(purl).Ancestors[0].Hashes)
}

func TestSPDX3HistoricalDependencies(t *testing.T) {
	image := &spdx.Package{ID: "image", Name: "image"}
	fork := &spdx.Package{ID: "fork", Name: "fork"}
	parent := &spdx.Package{ID: "parent", Name: "parent"}
	older := &spdx.Package{ID: "older", Name: "older"}
	dep := &spdx.Relationship{ID: "dep", Type: spdx.RelationshipType_DependsOn, From: image, To: spdx.ElementList{fork}}
	d := spdx.NewDocument(spdx.ProfileIdentifierType_Software, "test", nil, nil)
	d.ID = "https://example.com/doc"
	sbom := &spdx.SBOM{ID: "sbom", RootElements: spdx.ElementList{image}, SbomTypes: []spdx.SbomType{spdx.SbomType_Build}}
	d.RootElements = spdx.ElementList{sbom}
	sbom.Elements = spdx.ElementList{
		image, fork, parent, older, dep,
		&spdx.Relationship{ID: "fork-of", Type: spdx.RelationshipType_DescendantOf, From: fork, To: spdx.ElementList{parent}},
		&spdx.Relationship{ID: "parent-of", Type: spdx.RelationshipType_DescendantOf, From: parent, To: spdx.ElementList{older}},
		&spdx.Relationship{ID: "history-dep", Type: spdx.RelationshipType_DependsOn, From: parent, To: spdx.ElementList{older}},
	}
	read := func() *Imported {
		t.Helper()
		data, err := json.Marshal(d)
		require.NoError(t, err)
		out, err := Read(data)
		require.NoError(t, err)
		return out
	}
	out := read()
	require.Len(t, out.Components, 1)
	assert.Equal(t, "fork", out.Components[0].Name)
	assert.Len(t, out.Dependencies, 1, "no edges from history-only packages")

	// Installing the parent also installs its transitive dependencies, even with a cycle.
	dep.To = append(dep.To, parent)
	sbom.Elements = append(sbom.Elements, &spdx.Relationship{ID: "back", Type: spdx.RelationshipType_DependsOn, From: older, To: spdx.ElementList{parent}})
	out = read()
	assert.Len(t, out.Components, 3)
	assert.Len(t, out.Dependencies, 3)
}

func TestSPDXAggregateLicenseLimit(t *testing.T) {
	// The same expression is serialized once but rendered for every package.
	license := &spdx.LicenseExpression{ID: "shared", LicenseExpression: strings.Repeat("MIT OR ", 65536) + "MIT"}
	d := spdx.NewDocument(spdx.ProfileIdentifierType_Software, "test", nil, nil)
	d.ID = "https://example.com/doc"
	sbom := &spdx.SBOM{ID: "sbom", SbomTypes: []spdx.SbomType{spdx.SbomType_Build}}
	d.RootElements = spdx.ElementList{sbom}
	for i := range 40 {
		pkg := &spdx.Package{ID: fmt.Sprintf("pkg-%d", i), Name: "lib"}
		sbom.Elements = append(sbom.Elements, pkg, &spdx.Relationship{
			ID: fmt.Sprintf("rel-%d", i), From: pkg, Type: spdx.RelationshipType_HasDeclaredLicense, To: spdx.ElementList{license},
		})
	}
	data, err := json.Marshal(d)
	require.NoError(t, err)
	_, err = Read(data)
	require.ErrorContains(t, err, "SPDX license expressions too large")
}

func TestLicenseLimitCountsSharedHistory(t *testing.T) {
	// Only one license relationship, but every fork includes the parent.
	packages := map[string]*Component{
		"parent": {Ref: "parent", Licenses: []License{{Expression: strings.Repeat("x", maxSPDXExpressionBytes)}}},
	}
	parents := map[string][]string{}
	for i := range maxSPDXLicenseBytes/maxSPDXExpressionBytes + 1 {
		id := fmt.Sprintf("fork%d", i)
		packages[id] = &Component{Ref: id}
		parents[id] = []string{"parent"}
	}
	err := linkAncestors(packages, parents, func(id string) bool { return id != "parent" })
	require.ErrorContains(t, err, "SPDX license expressions too large")
}

func TestAggregateAncestryLimit(t *testing.T) {
	// Two forks share a small graph with 15 layers, two parents per layer.
	// Each expands to just under the limit, together they exceed it.
	packages := map[string]*Component{}
	parents := map[string][]string{}
	var previous []string
	for i := range 15 {
		layer := []string{fmt.Sprintf("a%d", i), fmt.Sprintf("b%d", i)}
		for _, id := range layer {
			packages[id] = &Component{Ref: id}
			parents[id] = previous
		}
		previous = layer
	}
	for _, id := range []string{"fork1", "fork2"} {
		packages[id] = &Component{Ref: id}
		parents[id] = previous
	}
	err := linkAncestors(packages, parents, func(id string) bool { return strings.HasPrefix(id, "fork") })
	require.ErrorContains(t, err, "ancestry too large across packages")
}
