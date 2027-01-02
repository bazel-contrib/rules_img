package bom

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	cdx "github.com/CycloneDX/cyclonedx-go"
	spdxjson "github.com/spdx/tools-golang/json"
	spdx "github.com/spdx/tools-golang/spdx"
	"github.com/spdx/tools-golang/spdx/v2/common"
)

// Imported is an existing SBOM, such as the SBOM of a base image.
type Imported struct {
	Format string
	// Described are the components the document describes (the base image).
	Described []Component
	// Components are all other components.
	Components   []Component
	Dependencies map[string][]string
	// ExtractedLicenses are the document's licenses that are not on the SPDX list.
	ExtractedLicenses []ExtractedLicense
	// ExternalDocuments are the document's SPDX imports.
	ExternalDocuments []ExternalDocument
	// Reference refers to the document.
	Reference ExternalBOM
}

// Unwrap returns the SBOM document inside data, which may be the document
// itself, an in-toto statement whose predicate is the document (or the
// document as a JSON string), a DSSE envelope of such a statement (as cosign's
// .att tags carry it), or a sigstore bundle with such an envelope.
// The wrapping is detected from the content, so a mislabeled attestation
// still unwraps. Signatures are not verified: that is up to the policy that
// consumes the resulting SBOM.
func Unwrap(data []byte) ([]byte, error) {
	for range 4 {
		var probe map[string]json.RawMessage
		if err := json.Unmarshal(data, &probe); err != nil {
			return nil, fmt.Errorf("not a JSON object: %w", err)
		}
		switch {
		case probe["dsseEnvelope"] != nil:
			// A sigstore bundle.
			data = probe["dsseEnvelope"]
		case probe["payload"] != nil && probe["payloadType"] != nil:
			// A DSSE envelope.
			var payload string
			if err := json.Unmarshal(probe["payload"], &payload); err != nil {
				return nil, fmt.Errorf("parsing the DSSE payload: %w", err)
			}
			decoded, err := base64.StdEncoding.DecodeString(payload)
			if err != nil {
				if decoded, err = base64.RawURLEncoding.DecodeString(payload); err != nil {
					return nil, fmt.Errorf("decoding the DSSE payload: %w", err)
				}
			}
			data = decoded
		case probe["predicate"] != nil && (probe["_type"] != nil || probe["predicateType"] != nil):
			// An in-toto statement. Some tools wrap the predicate as {"Data": "<document>"},
			// others (distroless, say) record the document as a JSON string.
			predicate := probe["predicate"]
			var wrapped struct {
				Data string `json:"Data"`
			}
			var document string
			if json.Unmarshal(predicate, &document) == nil {
				predicate = []byte(document)
			} else if json.Unmarshal(predicate, &wrapped) == nil && wrapped.Data != "" {
				predicate = []byte(wrapped.Data)
			}
			data = predicate
		default:
			return data, nil
		}
	}
	return nil, fmt.Errorf("too many levels of wrapping")
}

// DetectFormat returns "cyclonedx" or "spdx" for an SBOM document, or "".
func DetectFormat(doc []byte) string {
	format, _ := detectFormat(doc)
	return format
}

// Identify SPDX 3 by its JSON-LD context. A document can contain its
// elements directly, without a top-level @graph.
func detectFormat(doc []byte) (format string, spdx3 bool) {
	var probe struct {
		BOMFormat   string `json:"bomFormat"`
		SPDXVersion string `json:"spdxVersion"`
		Context     any    `json:"@context"`
	}
	if json.Unmarshal(doc, &probe) != nil {
		return "", false
	}
	const spdxContext = "https://spdx.org/rdf/3.0.1/spdx-context.jsonld"
	contexts, _ := probe.Context.([]any)
	switch {
	case probe.BOMFormat == "CycloneDX":
		return "cyclonedx", false
	case strings.HasPrefix(probe.SPDXVersion, "SPDX-2."):
		return "spdx", false
	case probe.Context == spdxContext, slices.Contains(contexts, spdxContext):
		return "spdx", true
	}
	return "", false
}

// Read parses an SBOM, unwrapping it first (see Unwrap).
func Read(data []byte) (*Imported, error) {
	doc, err := Unwrap(data)
	if err != nil {
		return nil, err
	}
	var imported *Imported
	format, spdx3 := detectFormat(doc)
	switch format {
	case "cyclonedx":
		imported, err = readCycloneDX(doc)
	case "spdx":
		imported, err = readSPDX(doc, spdx3)
	default:
		return nil, fmt.Errorf("not a CycloneDX or SPDX JSON document")
	}
	if err != nil {
		return nil, err
	}
	imported.Reference.SHA256, imported.Reference.SHA1 = Checksums(doc)
	return imported, nil
}

func readCycloneDX(doc []byte) (*Imported, error) {
	var bom cdx.BOM
	if err := cdx.NewBOMDecoder(bytes.NewReader(doc), cdx.BOMFileFormatJSON).Decode(&bom); err != nil {
		return nil, fmt.Errorf("parsing CycloneDX: %w", err)
	}
	imported := &Imported{Format: "cyclonedx", Dependencies: map[string][]string{}}
	if bom.SerialNumber != "" {
		imported.Reference.URL = fmt.Sprintf("urn:cdx:%s/%d", strings.TrimPrefix(bom.SerialNumber, "urn:uuid:"), bom.Version)
	}
	imported.Reference.Format = "cyclonedx"
	// contains records which component a nested component is part of (an
	// assembly's): what the dependency graph says otherwise.
	contains := map[string][]string{}
	if bom.Metadata != nil && bom.Metadata.Component != nil {
		described := fromCycloneDX(*bom.Metadata.Component)
		imported.Described = append(imported.Described, described)
		imported.Reference.DescribedID = described.Ref
		if bom.Metadata.Component.Components != nil {
			collectCycloneDX(*bom.Metadata.Component.Components, described.Ref, &imported.Components, contains)
		}
	}
	if bom.Components != nil {
		collectCycloneDX(*bom.Components, "", &imported.Components, contains)
	}
	if bom.Dependencies != nil {
		for _, dependency := range *bom.Dependencies {
			if dependency.Dependencies != nil {
				imported.Dependencies[dependency.Ref] = append(imported.Dependencies[dependency.Ref], *dependency.Dependencies...)
			}
		}
	}
	for parent, children := range contains {
		if _, ok := imported.Dependencies[parent]; !ok {
			imported.Dependencies[parent] = children
		}
	}

	// A bom-ref identifies a component in its own document only: those of the
	// components without a package URL (to tell them apart by) are scoped to
	// the document, so that two documents' "lib-1" don't become one once
	// merged. The described component keeps its own, which others refer to.
	// The document's serial number identifies it however it was encoded (in
	// an attestation, say); without one, its bytes do.
	identity := doc
	if imported.Reference.URL != "" {
		identity = []byte(imported.Reference.URL)
	}
	sum := sha256.Sum256(identity)
	scope := hex.EncodeToString(sum[:6])
	for _, c := range imported.Described {
		scopeCycloneDXAncestors(c.Ancestors, scope)
	}
	scoped := map[string]string{}
	for i, c := range imported.Components {
		scopeCycloneDXAncestors(c.Ancestors, scope)
		// Refs that are scoped already (by the document they first came from,
		// which an SBOM written here carries over) stay: the same package of the
		// same base SBOM, inherited by two images, is the same component.
		alreadyScoped := scopedRefPattern.MatchString(c.Ref)
		if c.PURL == "" && !alreadyScoped && (len(imported.Described) == 0 || c.Ref != imported.Described[0].Ref) {
			scoped[c.Ref] = "cdx:" + scope + ":" + c.Ref
			imported.Components[i].Ref = scoped[c.Ref]
		}
	}
	if len(scoped) > 0 {
		mapRef := func(ref string) string {
			if s, ok := scoped[ref]; ok {
				return s
			}
			return ref
		}
		dependencies := map[string][]string{}
		for from, tos := range imported.Dependencies {
			for _, to := range tos {
				dependencies[mapRef(from)] = append(dependencies[mapRef(from)], mapRef(to))
			}
		}
		imported.Dependencies = dependencies
	}
	return imported, nil
}

// A pedigree has no dependency edges to remap, so prefer a package URL
// to an ancestor's document-local bom-ref wherever one is available.
func scopeCycloneDXAncestors(ancestors []Component, scope string) {
	for i := range ancestors {
		a := &ancestors[i]
		if a.PURL != "" {
			a.Ref = a.PURL
		} else if !scopedRefPattern.MatchString(a.Ref) {
			a.Ref = "cdx:" + scope + ":" + a.Ref
		}
		scopeCycloneDXAncestors(a.Ancestors, scope)
	}
}

func collectCycloneDX(components []cdx.Component, parent string, into *[]Component, contains map[string][]string) {
	for _, c := range components {
		component := fromCycloneDX(c)
		*into = append(*into, component)
		if parent != "" {
			contains[parent] = append(contains[parent], component.Ref)
		}
		if c.Components != nil {
			collectCycloneDX(*c.Components, component.Ref, into, contains)
		}
	}
}

func fromCycloneDXPatch(patch cdx.Patch) Patch {
	p := Patch{Type: string(patch.Type), Name: "patch"}
	if patch.Diff != nil && patch.Diff.URL != "" {
		p.URL = patch.Diff.URL
		if u, err := url.Parse(p.URL); err == nil && u.Path != "" {
			p.Name = path.Base(u.Path)
		}
	}
	if patch.Resolves != nil {
		for _, issue := range *patch.Resolves {
			p.Resolves = append(p.Resolves, issue.ID)
		}
	}
	return p
}

func fromCycloneDX(c cdx.Component) Component {
	component := Component{
		Ref:         c.BOMRef,
		Type:        string(c.Type),
		Group:       c.Group,
		Name:        c.Name,
		Version:     c.Version,
		PURL:        c.PackageURL,
		Description: c.Description,
		Source:      sourceFromCycloneDX(c.Properties),
	}
	if component.Ref == "" {
		component.Ref = c.PackageURL
	}
	if component.Ref == "" {
		component.Ref = "component:" + c.Group + "/" + c.Name + "@" + c.Version
	}
	if c.CPE != "" {
		component.CPEs = []string{c.CPE}
	}
	if c.Properties != nil {
		for _, property := range *c.Properties {
			if property.Name == "bazel:cpe" && !slices.Contains(component.CPEs, property.Value) {
				component.CPEs = append(component.CPEs, property.Value)
			}
		}
	}
	if supplier := c.Supplier; supplier != nil {
		component.Supplier.Name = supplier.Name
		if supplier.URL != nil && len(*supplier.URL) > 0 {
			component.Supplier.URL = (*supplier.URL)[0]
		}
		if supplier.Contact != nil && len(*supplier.Contact) > 0 {
			component.Supplier.Email = (*supplier.Contact)[0].Email
		}
	}
	component.Originator.Name = c.Publisher
	if pedigree := c.Pedigree; pedigree != nil {
		component.PedigreeNotes = pedigree.Notes
		if pedigree.Ancestors != nil {
			for _, ancestor := range *pedigree.Ancestors {
				component.Ancestors = append(component.Ancestors, fromCycloneDX(ancestor))
			}
		}
		if pedigree.Patches != nil {
			for _, patch := range *pedigree.Patches {
				component.Patches = append(component.Patches, fromCycloneDXPatch(patch))
			}
		}
	}
	if c.Licenses != nil {
		for _, choice := range *c.Licenses {
			switch {
			case choice.Expression != "":
				component.Licenses = append(component.Licenses, License{Expression: choice.Expression})
			case choice.License != nil && choice.License.ID != "":
				component.Licenses = append(component.Licenses, License{Expression: choice.License.ID})
			case choice.License != nil && choice.License.Name != "":
				license := License{Name: choice.License.Name}
				if choice.License.Text != nil && choice.License.Text.Content != "" && choice.License.Text.Encoding == "" {
					license.Text = choice.License.Text.Content
				}
				component.Licenses = append(component.Licenses, license)
			}
		}
	}
	if c.Hashes != nil {
		component.Hashes = map[string]string{}
		for _, hash := range *c.Hashes {
			component.Hashes[string(hash.Algorithm)] = hash.Value
		}
	}
	if c.ExternalReferences != nil {
		for _, ref := range *c.ExternalReferences {
			switch {
			case ref.Type == cdx.ERTypeDistribution && component.DownloadURL == "":
				component.DownloadURL = ref.URL
			case ref.Type == cdx.ERTypeBOM && ref.URL != "":
				// An SBOM of the component that lives elsewhere (another
				// document, an SBOM database, ...): keep pointing at it.
				external := ExternalBOM{URL: ref.URL, Comment: ref.Comment}
				if strings.HasPrefix(ref.URL, "urn:cdx:") {
					external.Format = "cyclonedx"
				}
				if ref.Hashes != nil {
					for _, hash := range *ref.Hashes {
						switch hash.Algorithm {
						case cdx.HashAlgoSHA256:
							external.SHA256 = hash.Value
						case cdx.HashAlgoSHA1:
							external.SHA1 = hash.Value
						}
					}
				}
				component.ExternalBOMs = append(component.ExternalBOMs, external)
			}
		}
	}
	return component
}

var spdxPurposeTypes = map[string]string{
	"APPLICATION":      TypeApplication,
	"CONTAINER":        TypeContainer,
	"FILE":             TypeFile,
	"FRAMEWORK":        TypeFramework,
	"LIBRARY":          TypeLibrary,
	"OPERATING-SYSTEM": TypeOperatingSystem,
	"OPERATING_SYSTEM": TypeOperatingSystem,
}

func readSPDX(doc []byte, spdx3 bool) (_ *Imported, err error) {
	// The document comes from a registry: whatever else the decoder can't
	// cope with is an unreadable SBOM, not a crash.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("parsing SPDX: %v", r)
		}
	}()
	if spdx3 {
		return readSPDX3(doc)
	}
	var elements map[string]json.RawMessage
	if err := json.Unmarshal(doc, &elements); err != nil {
		return nil, err
	}
	if err := checkSPDXElements(elements); err != nil {
		return nil, fmt.Errorf("parsing SPDX: %w", err)
	}
	document, err := spdxjson.Read(bytes.NewReader(doc))
	if err != nil {
		return nil, fmt.Errorf("parsing SPDX: %w", err)
	}
	imported := &Imported{
		Format:       "spdx",
		Dependencies: map[string][]string{},
		Reference:    ExternalBOM{Format: "spdx", URL: document.DocumentNamespace},
	}
	// Packages without a purl are scoped to the document, so two documents'
	// SPDXRef-Package-1 don't collide once merged.
	scope, _ := Checksums([]byte(document.DocumentNamespace))
	refOf := map[common.ElementID]string{}
	components := map[common.ElementID]Component{}
	var order []common.ElementID
	for _, pkg := range document.Packages {
		component := fromSPDX(pkg, scope[:12])
		refOf[pkg.PackageSPDXIdentifier] = component.Ref
		components[pkg.PackageSPDXIdentifier] = component
		order = append(order, pkg.PackageSPDXIdentifier)
	}
	type externalDoc struct{ URI, SHA1, SHA256 string }
	externalDocs := map[string]externalDoc{}
	for _, external := range document.ExternalDocumentReferences {
		doc := externalDoc{URI: external.URI}
		if external.Checksum.Algorithm == common.SHA1 {
			doc.SHA1 = external.Checksum.Value
		} else if external.Checksum.Algorithm == common.SHA256 {
			doc.SHA256 = external.Checksum.Value
		}
		externalDocs[string(external.DocumentRefID)] = doc
	}
	described := map[common.ElementID]bool{}
	for _, relationship := range document.Relationships {
		a, b := relationship.RefA, relationship.RefB
		if a.DocumentRefID != "" || b.DocumentRefID != "" {
			// A package of this document described by one of another (a
			// stub's subject, whose full SBOM is elsewhere): kept as a
			// reference to that document. Other edges to other documents
			// aren't part of this one's graph.
			if strings.EqualFold(relationship.Relationship, "DESCRIBED_BY") && a.DocumentRefID == "" && b.DocumentRefID != "" {
				if external, ok := externalDocs[string(b.DocumentRefID)]; ok {
					if c, ok := components[a.ElementRefID]; ok {
						c.ExternalBOMs = append(c.ExternalBOMs, ExternalBOM{
							Format:      "spdx",
							URL:         external.URI,
							SHA1:        external.SHA1,
							SHA256:      external.SHA256,
							DescribedID: "SPDXRef-" + string(b.ElementRefID),
						})
						components[a.ElementRefID] = c
					}
				}
			}
			continue
		}
		switch strings.ToUpper(relationship.Relationship) {
		case "DESCRIBES":
			if a.ElementRefID == "DOCUMENT" {
				described[b.ElementRefID] = true
			}
		case "DESCRIBED_BY":
			if b.ElementRefID == "DOCUMENT" {
				described[a.ElementRefID] = true
			}
		case "DEPENDS_ON", "CONTAINS", "DYNAMIC_LINK", "STATIC_LINK", "RUNTIME_DEPENDENCY_OF":
			if refOf[a.ElementRefID] != "" && refOf[b.ElementRefID] != "" {
				from, to := refOf[a.ElementRefID], refOf[b.ElementRefID]
				if strings.ToUpper(relationship.Relationship) == "RUNTIME_DEPENDENCY_OF" {
					from, to = to, from
				}
				imported.Dependencies[from] = append(imported.Dependencies[from], to)
			}
		case "DEPENDENCY_OF", "CONTAINED_BY":
			if refOf[a.ElementRefID] != "" && refOf[b.ElementRefID] != "" {
				imported.Dependencies[refOf[b.ElementRefID]] = append(imported.Dependencies[refOf[b.ElementRefID]], refOf[a.ElementRefID])
			}
		}
	}
	for _, id := range order {
		if described[id] {
			imported.Described = append(imported.Described, components[id])
			if imported.Reference.DescribedID == "" {
				imported.Reference.DescribedID = string(id)
			}
		} else {
			imported.Components = append(imported.Components, components[id])
		}
	}
	// Its license identifiers are its own: once merged with other documents,
	// two LicenseRef-local of different texts must stay apart.
	for _, other := range document.OtherLicenses {
		imported.ExtractedLicenses = append(imported.ExtractedLicenses, ExtractedLicense{
			ID:   scopeLicenseRefs(other.LicenseIdentifier, scope[:12]),
			Name: other.LicenseName,
			Text: other.ExtractedText,
		})
	}
	used := map[string]bool{}
	for _, c := range append(slices.Clone(imported.Described), imported.Components...) {
		for _, license := range c.Licenses {
			for _, match := range documentRefPattern.FindAllStringSubmatch(license.Expression, -1) {
				used[match[1]] = true
			}
		}
	}
	for _, external := range document.ExternalDocumentReferences {
		// The decoder has taken the DocumentRef- off already: what is left is
		// the id, even if it starts with DocumentRef- itself.
		id := scopeLicenseRefs("DocumentRef-"+string(external.DocumentRefID), scope[:12])
		if used[id] {
			imported.ExternalDocuments = append(imported.ExternalDocuments, ExternalDocument{
				ID:           id,
				URI:          external.URI,
				LocationHint: external.URI,
				Hashes:       map[string]string{cycloneDXHashAlgorithm(string(external.Checksum.Algorithm)): external.Checksum.Value},
			})
		}
	}
	return imported, nil
}

var (
	// scopedRefPattern matches a reference this tool scoped to a document
	// (cdx:<scope>:..., spdx:<scope>:...): any other prefix (cdx:vendor:lib)
	// is a bom-ref like any other.
	scopedRefPattern = regexp.MustCompile(`^(cdx|spdx):[0-9a-f]{12}:`)
	// licenseRefPattern matches the license references of an SPDX license
	// expression: LicenseRef-<id> or AdditionRef-<id>, possibly of another document,
	// DocumentRef-<doc>:LicenseRef-<id>.
	licenseRefPattern = regexp.MustCompile(`(DocumentRef-[A-Za-z0-9.\-]+:)?(?:LicenseRef|AdditionRef)-[A-Za-z0-9.\-]+|DocumentRef-[A-Za-z0-9.\-]+`)
	// documentRefPattern matches the DocumentRef-<doc> of a reference to a
	// license of another document.
	documentRefPattern = regexp.MustCompile(`(DocumentRef-[A-Za-z0-9.\-]+):LicenseRef-`)
)

// scopeLicenseRefs prefixes the identifiers that a document defines, used in
// expression, with scope, the scope of that document: its LicenseRef-<id> and
// DocumentRef-<doc>. The LicenseRef of DocumentRef-<doc>:LicenseRef-<id> is
// defined by the other document, and stays as it is.
func scopeLicenseRefs(expression, scope string) string {
	return licenseRefPattern.ReplaceAllStringFunc(expression, func(ref string) string {
		local, other, external := strings.Cut(ref, ":")
		for _, prefix := range []string{"DocumentRef-", "LicenseRef-", "AdditionRef-"} {
			if strings.HasPrefix(local, prefix) {
				local = prefix + scope + "-" + strings.TrimPrefix(local, prefix)
			}
		}
		if external {
			return local + ":" + other
		}
		return local
	})
}

// checkSPDXElements rejects a document with a null among its packages, files,
// snippets or relationships, which the decoder would dereference.
func checkSPDXElements(elements map[string]json.RawMessage) error {
	for _, key := range []string{"packages", "files", "snippets", "relationships", "hasExtractedLicensingInfos", "externalDocumentRefs"} {
		raw, ok := elements[key]
		if !ok {
			continue
		}
		var list []json.RawMessage
		if err := json.Unmarshal(raw, &list); err != nil {
			continue // Not a list: the decoder reports it.
		}
		for i, element := range list {
			if string(bytes.TrimSpace(element)) == "null" {
				return fmt.Errorf("%s[%d] is null", key, i)
			}
		}
	}
	return nil
}

func fromSPDX(pkg *spdx.Package, scope string) Component {
	component := Component{
		Type:        TypeLibrary,
		Name:        pkg.PackageName,
		Version:     pkg.PackageVersion,
		Description: pkg.PackageDescription,
		Source:      sourceFromSPDX(pkg.PackageSourceInfo),
	}
	if t, ok := spdxPurposeTypes[strings.ToUpper(pkg.PrimaryPackagePurpose)]; ok {
		component.Type = t
	}
	for _, ref := range pkg.PackageExternalReferences {
		category := strings.ReplaceAll(strings.ToUpper(ref.Category), "_", "-")
		switch {
		case category == "PACKAGE-MANAGER" && ref.RefType == "purl" && component.PURL == "":
			component.PURL = ref.Locator
		case category == "SECURITY" && (ref.RefType == "cpe23Type" || ref.RefType == "cpe22Type"):
			component.CPEs = append(component.CPEs, ref.Locator)
		}
	}
	component.Ref = component.PURL
	if component.Ref == "" {
		component.Ref = "spdx:" + scope + ":" + string(pkg.PackageSPDXIdentifier)
	}
	if pkg.PackageSupplier != nil && pkg.PackageSupplier.Supplier != "" && pkg.PackageSupplier.Supplier != "NOASSERTION" {
		component.Supplier = Agent{Name: pkg.PackageSupplier.Supplier, Person: pkg.PackageSupplier.SupplierType == "Person"}
	}
	// The declared and the concluded license are different statements, and
	// both are kept: the concluded one first, which CycloneDX shows.
	for _, license := range []License{{Expression: pkg.PackageLicenseConcluded, Concluded: true}, {Expression: pkg.PackageLicenseDeclared}} {
		// NONE says that there is no license: a statement of its own, unlike
		// NOASSERTION.
		if license.Expression != "" && license.Expression != "NOASSERTION" {
			license.Expression = scopeLicenseRefs(license.Expression, scope)
			component.Licenses = append(component.Licenses, license)
		}
	}
	if location := pkg.PackageDownloadLocation; location != "" && location != "NOASSERTION" && location != "NONE" {
		component.DownloadURL = location
	}
	for _, checksum := range pkg.PackageChecksums {
		if component.Hashes == nil {
			component.Hashes = map[string]string{}
		}
		component.Hashes[cycloneDXHashAlgorithm(string(checksum.Algorithm))] = checksum.Value
	}
	return component
}

// cycloneDXHashAlgorithm maps an SPDX checksum algorithm (SHA256) to CycloneDX's name (SHA-256).
func cycloneDXHashAlgorithm(algorithm string) string {
	switch algorithm {
	case "SHA1":
		return "SHA-1"
	case "SHA224":
		return "SHA-224"
	case "SHA256":
		return "SHA-256"
	case "SHA384":
		return "SHA-384"
	case "SHA512":
		return "SHA-512"
	}
	return algorithm
}
