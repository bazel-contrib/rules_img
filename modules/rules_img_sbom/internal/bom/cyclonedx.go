package bom

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"slices"
	"strings"

	cdx "github.com/CycloneDX/cyclonedx-go"
	supplychain "github.com/bazel-contrib/supply-chain/lib/supplychain-go"
	"github.com/google/uuid"
)

// ToolName identifies the generator in the documents it writes.
const ToolName = "rules_img_sbom"

// WriteCycloneDX encodes doc as CycloneDX 1.6 JSON. Its serial number is
// derived from serial (see CycloneDXSerial) and the document's content.
func WriteCycloneDX(doc Document, serial string) ([]byte, error) {
	bom := cdx.NewBOM()
	bom.Version = 1
	extracted := map[string]ExtractedLicense{}
	for _, l := range doc.ExtractedLicenses {
		extracted[l.ID] = l
	}
	primary, err := toCycloneDX(doc.Primary, extracted)
	if err != nil {
		return nil, err
	}
	bom.Metadata = &cdx.Metadata{
		Component: &primary,
		Tools: &cdx.ToolsChoice{Components: &[]cdx.Component{{
			Type: cdx.ComponentTypeApplication,
			Name: ToolName,
		}}},
	}
	if !doc.Created.IsZero() && doc.Created.Unix() != 0 {
		bom.Metadata.Timestamp = doc.Created.UTC().Format("2006-01-02T15:04:05Z")
	}
	if len(doc.Components) > 0 {
		components := make([]cdx.Component, 0, len(doc.Components))
		for _, c := range doc.Components {
			component, err := toCycloneDX(c, extracted)
			if err != nil {
				return nil, err
			}
			components = append(components, component)
		}
		bom.Components = &components
	}
	if len(doc.Dependencies) > 0 && !doc.OmitCycloneDXDependencies {
		refs := sortedKeys(doc.Dependencies)
		dependencies := make([]cdx.Dependency, 0, len(refs))
		for _, ref := range refs {
			on := append([]string(nil), doc.Dependencies[ref]...)
			dependencies = append(dependencies, cdx.Dependency{Ref: ref, Dependencies: &on})
		}
		bom.Dependencies = &dependencies
	}

	return encodeWithContentSerial(bom, serial)
}

// encodeWithContentSerial encodes bom with a serial number derived from name
// and from the document itself: a document that says something else gets
// another serial number (so that a BOM-Link to it identifies it), and a rebuild
// of the same document the same one.
func encodeWithContentSerial(bom *cdx.BOM, name string) ([]byte, error) {
	encode := func() ([]byte, error) {
		var buf bytes.Buffer
		if err := cdx.NewBOMEncoder(&buf, cdx.BOMFileFormatJSON).EncodeVersion(bom, cdx.SpecVersion1_6); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	bom.SerialNumber = ""
	content, err := encode()
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(content)
	bom.SerialNumber = "urn:uuid:" + uuid.NewSHA1(uuid.NameSpaceURL, []byte(name+"\n"+hex.EncodeToString(sum[:]))).String()
	return encode()
}

// toCycloneDX converts c. extracted are the licenses the document defines
// (inherited from SPDX documents), by their LicenseRef.
func toCycloneDX(c Component, extracted map[string]ExtractedLicense) (cdx.Component, error) {
	component := cdx.Component{
		BOMRef:      c.Ref,
		Type:        cdx.ComponentType(c.Type),
		Group:       c.Group,
		Name:        c.Name,
		Version:     c.Version,
		PackageURL:  c.PURL,
		Description: c.Description,
	}
	if component.Type == "" {
		component.Type = cdx.ComponentTypeLibrary
	}
	if len(c.CPEs) > 0 {
		component.CPE = c.CPEs[0]
	}
	if supplier := c.Supplier; supplier.Name != "" {
		component.Supplier = &cdx.OrganizationalEntity{Name: supplier.Name}
		if supplier.URL != "" {
			component.Supplier.URL = &[]string{supplier.URL}
		}
		if supplier.Email != "" {
			component.Supplier.Contact = &[]cdx.OrganizationalContact{{Name: supplier.Name, Email: supplier.Email}}
		}
	}
	component.Publisher = c.Originator.Name
	if len(c.Ancestors) > 0 || len(c.Patches) > 0 || c.PedigreeNotes != "" {
		pedigree, err := cycloneDXPedigree(c, extracted)
		if err != nil {
			return cdx.Component{}, err
		}
		component.Pedigree = pedigree
	}
	// Where both are known, the concluded license is shown (CycloneDX has
	// either several licenses or a single expression, not both statements).
	concluded := slices.ContainsFunc(c.Licenses, func(l License) bool { return l.Concluded })
	var licenses cdx.Licenses
	for _, license := range c.Licenses {
		if concluded && !license.Concluded {
			continue
		}
		switch {
		case license.Expression == "NONE" || license.Expression == "NOASSERTION":
			// No license (or none known): nothing CycloneDX can list.
		case license.Attribute != nil:
			rendered, err := licensesOf(license.Attribute)
			if err != nil {
				return cdx.Component{}, fmt.Errorf("license of %s: %w", c.Name, err)
			}
			if rendered != nil {
				licenses = append(licenses, *rendered...)
			}
		case extracted[license.Expression].ID != "":
			// A license the document defines: named, with its text.
			e := extracted[license.Expression]
			named := cdx.License{Name: e.Name}
			if named.Name == "" {
				named.Name = e.ID
			}
			if e.Text != "" && e.Text != "NOASSERTION" {
				named.Text = &cdx.AttachedText{ContentType: "text/plain", Content: e.Text}
			}
			licenses = append(licenses, cdx.LicenseChoice{License: &named})
		case license.Expression != "" && isSingleLicenseID(license.Expression):
			licenses = append(licenses, cdx.LicenseChoice{License: &cdx.License{ID: license.Expression}})
		case license.Expression != "":
			licenses = append(licenses, cdx.LicenseChoice{Expression: license.Expression})
		case license.Name != "":
			named := cdx.License{Name: license.Name}
			if license.Text != "" {
				named.Text = &cdx.AttachedText{ContentType: "text/plain", Content: license.Text}
			}
			licenses = append(licenses, cdx.LicenseChoice{License: &named})
		}
	}
	// CycloneDX allows several licenses, or a single expression.
	if len(licenses) > 1 {
		for _, choice := range licenses {
			if choice.Expression != "" {
				licenses = cdx.Licenses{choice}
				break
			}
		}
	}
	if len(licenses) > 0 {
		component.Licenses = &licenses
	}
	// Only the algorithms CycloneDX 1.6 has (an SPDX package may have others,
	// such as SHA224).
	var hashes []cdx.Hash
	for _, algorithm := range sortedKeys(c.Hashes) {
		if cycloneDXHashAlgorithms[algorithm] {
			hashes = append(hashes, cdx.Hash{Algorithm: cdx.HashAlgorithm(algorithm), Value: c.Hashes[algorithm]})
		}
	}
	if len(hashes) > 0 {
		component.Hashes = &hashes
	}
	var references []cdx.ExternalReference
	if c.DownloadURL != "" {
		references = append(references, cdx.ExternalReference{Type: cdx.ERTypeDistribution, URL: c.DownloadURL})
	}
	for _, external := range c.ExternalBOMs {
		reference := cdx.ExternalReference{Type: cdx.ERTypeBOM, URL: external.URL}
		var hashes []cdx.Hash
		if external.SHA256 != "" {
			hashes = append(hashes, cdx.Hash{Algorithm: cdx.HashAlgoSHA256, Value: external.SHA256})
		}
		if len(hashes) > 0 {
			reference.Hashes = &hashes
		}
		reference.Comment = external.Comment
		if reference.Comment == "" && !external.OmitComment {
			var comment []string
			if external.Format != "" {
				comment = append(comment, external.Format+" SBOM")
			} else {
				comment = append(comment, "SBOM")
			}
			if external.Artifact != "" {
				comment = append(comment, "OCI artifact "+external.Artifact)
			}
			reference.Comment = strings.Join(comment, ", ")
		}
		if reference.URL != "" {
			references = append(references, reference)
		}
	}
	if len(references) > 0 {
		component.ExternalReferences = &references
	}
	properties := sourceProperties(c)
	// CycloneDX has one cpe field. Follow supply_chain_tools for aliases.
	for i, cpe := range c.CPEs {
		if i > 0 {
			properties = append(properties, cdx.Property{Name: "bazel:cpe", Value: cpe})
		}
	}
	if len(properties) > 0 {
		component.Properties = &properties
	}
	return component, nil
}

// isSingleLicenseID reports whether an expression is a single license identifier.
// cycloneDXHashAlgorithms are the hash algorithms of CycloneDX 1.6.
var cycloneDXHashAlgorithms = map[string]bool{
	"MD5": true, "SHA-1": true, "SHA-256": true, "SHA-384": true, "SHA-512": true,
	"SHA3-256": true, "SHA3-384": true, "SHA3-512": true,
	"BLAKE2b-256": true, "BLAKE2b-384": true, "BLAKE2b-512": true, "BLAKE3": true,
}

// A custom LicenseRef (or one of another document) isn't one: CycloneDX's
// license IDs are those of the SPDX list, and expressions take the rest.
func isSingleLicenseID(expression string) bool {
	return expression != "" && !strings.ContainsAny(expression, " ()") && !strings.HasSuffix(expression, "+") &&
		!strings.HasPrefix(expression, "LicenseRef-") && !strings.HasPrefix(expression, "DocumentRef-")
}

// licensesOf converts the license attribute of a package to CycloneDX: a
// license identified by its SPDX identifier, or by its name (and with its
// text) if it is custom. Anything else is an SPDX license expression.
//
// Copied from https://github.com/bazel-contrib/supply-chain/blob/c18a7daa7a4ed5e6d523a19f070c0cba19118419/lib/supplychain-go/cmd/cyclonedx/cyclonedx.go (Apache-2.0),
// and changed to include the text of a custom license, as SPDX does.
func licensesOf(attribute *supplychain.LicenseAttribute) (*cdx.Licenses, error) {
	if attribute == nil {
		return nil, nil
	}

	root := attribute.Root()
	if !root.IsSingle() || root.OrLater {
		return &cdx.Licenses{{Expression: root.String()}}, nil
	}
	kind := root.Kind
	license := cdx.License{ID: kind.Identifier}
	if kind.IsCustom() {
		license = cdx.License{Name: kind.Name}
		if license.Name == "" {
			license.Name = kind.Identifier
		}
		texts, err := attribute.Texts()
		if err != nil {
			return nil, fmt.Errorf("reading the license text: %w", err)
		}
		if text, ok := texts[kind.Identifier]; ok {
			license.Text = &cdx.AttachedText{ContentType: "text/plain", Content: text}
		}
	}
	return &cdx.Licenses{{License: &license}}, nil
}

// CycloneDX keeps upstream packages in the pedigree, outside the dependency
// graph. A patch has no checksum or description field, so keep its description
// and local path in the pedigree notes, like supply_chain_tools.
func cycloneDXPedigree(c Component, extracted map[string]ExtractedLicense) (*cdx.Pedigree, error) {
	pedigree := &cdx.Pedigree{Notes: c.PedigreeNotes}
	var ancestors []cdx.Component
	for _, ancestor := range c.Ancestors {
		a, err := toCycloneDX(ancestor, extracted)
		if err != nil {
			return nil, err
		}
		a.BOMRef = ""
		ancestors = append(ancestors, a)
	}
	if len(ancestors) > 0 {
		pedigree.Ancestors = &ancestors
	}
	var patches []cdx.Patch
	for _, p := range c.Patches {
		patch := cdx.Patch{Type: cdx.PatchType(p.Type)}
		if patch.Type == "" {
			// SPDX has no patch type.
			patch.Type = cdx.PatchTypeUnofficial
		}
		if p.URL != "" {
			patch.Diff = &cdx.Diff{URL: p.URL}
		}
		var issues []cdx.Issue
		for _, id := range p.Resolves {
			issue := cdx.Issue{Type: cdx.IssueTypeDefect, ID: id}
			upper := strings.ToUpper(id)
			if strings.HasPrefix(upper, "CVE-") || strings.HasPrefix(upper, "GHSA-") {
				issue.Type = cdx.IssueTypeSecurity
			}
			if u, err := url.Parse(id); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
				issue.References = &[]string{id}
			}
			issues = append(issues, issue)
		}
		if len(issues) > 0 {
			patch.Resolves = &issues
		}
		patches = append(patches, patch)
		if note := strings.TrimSpace(p.Description + " " + p.Comment); note != "" {
			if pedigree.Notes != "" {
				pedigree.Notes += "\n"
			}
			pedigree.Notes += p.Name + ": " + note
		}
	}
	if len(patches) > 0 {
		pedigree.Patches = &patches
	}
	return pedigree, nil
}
