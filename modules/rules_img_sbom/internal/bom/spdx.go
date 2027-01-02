package bom

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	spdx "github.com/spdx/tools-golang/spdx/v3/v3_0"
)

var spdxPurposes = map[string]spdx.SoftwarePurpose{
	TypeApplication:     spdx.SoftwarePurpose_Application,
	TypeContainer:       spdx.SoftwarePurpose_Container,
	TypeFile:            spdx.SoftwarePurpose_File,
	TypeFramework:       spdx.SoftwarePurpose_Framework,
	TypeLibrary:         spdx.SoftwarePurpose_Library,
	TypeOperatingSystem: spdx.SoftwarePurpose_OperatingSystem,
}

var spdxChecksumAlgorithms = map[string]spdx.HashAlgorithm{
	"SHA-1":       spdx.HashAlgorithm_Sha1,
	"SHA-224":     spdx.HashAlgorithm_Sha224,
	"SHA-256":     spdx.HashAlgorithm_Sha256,
	"SHA-384":     spdx.HashAlgorithm_Sha384,
	"SHA-512":     spdx.HashAlgorithm_Sha512,
	"SHA3-224":    spdx.HashAlgorithm_Sha3_224,
	"SHA3-256":    spdx.HashAlgorithm_Sha3_256,
	"SHA3-384":    spdx.HashAlgorithm_Sha3_384,
	"SHA3-512":    spdx.HashAlgorithm_Sha3_512,
	"BLAKE2b-256": spdx.HashAlgorithm_Blake2b256,
	"BLAKE2b-384": spdx.HashAlgorithm_Blake2b384,
	"BLAKE2b-512": spdx.HashAlgorithm_Blake2b512,
	"BLAKE3":      spdx.HashAlgorithm_Blake3,
	"MD2":         spdx.HashAlgorithm_Md2,
	"MD4":         spdx.HashAlgorithm_Md4,
	"MD5":         spdx.HashAlgorithm_Md5,
	"MD6":         spdx.HashAlgorithm_Md6,
	"ADLER32":     spdx.HashAlgorithm_Adler32,
}

// WriteSPDX encodes doc as an SPDX 3.0.1 JSON-LD document. Its root is a
// software SBOM whose root package is the image.
func WriteSPDX(doc Document, namespace string) ([]byte, error) {
	d := spdx.NewDocument(spdx.ProfileIdentifierType_Software, doc.Primary.Name,
		&spdx.SoftwareAgent{ID: "creator", Name: ToolName}, &spdx.Tool{ID: "tool", Name: ToolName})
	d.ID = namespace
	d.ProfileConformances = append(d.ProfileConformances, spdx.ProfileIdentifierType_SimpleLicensing, spdx.ProfileIdentifierType_ExpandedLicensing)
	d.Name = doc.Primary.Name
	created := doc.Created
	if created.IsZero() {
		created = time.Unix(0, 0)
	}
	d.CreationInfo.(*spdx.CreationInfo).Created = created.UTC()
	d.DataLicense = &spdx.ListedLicense{ID: "https://spdx.org/licenses/CC0-1.0", Name: "CC0-1.0"}
	sbom := &spdx.SBOM{ID: "sbom", SbomTypes: []spdx.SbomType{spdx.SbomType_Build}}
	d.RootElements = spdx.ElementList{sbom}
	packages := map[string]*spdx.Package{}
	// The Java verifier needs the Agent type for suppliedBy. Only assert
	// the type implied by the reference, without inventing a name or role.
	agents := map[string]*spdx.Agent{}
	importedAgent := func(uri string) *spdx.Agent {
		if agents[uri] == nil {
			agents[uri] = &spdx.Agent{ID: uri}
		}
		return agents[uri]
	}
	// tools-golang would serialize an imported dependency as a local
	// element. Attach the target IRI directly to the serialized relationship.
	externalTargets := map[string]string{}
	relate := func(from *spdx.Package, kind spdx.RelationshipType, to ...spdx.AnyElement) string {
		// The reader sorts relationships by ID. Keep declaration order
		// when an index incorporates multiple patches or ancestors.
		id := fmt.Sprintf("rel-%08d", len(sbom.Elements))
		sbom.Elements = append(sbom.Elements, &spdx.Relationship{
			ID:   id,
			Type: kind,
			From: from,
			To:   to,
		})
		return id
	}
	licenses := newSPDXLicenses(doc, sbom)
	ancestorCount := 0
	var addPackage func(Component, string) (*spdx.Package, error)
	addPackage = func(c Component, id string) (*spdx.Package, error) {
		pkg := spdxPackage(c, id)
		sbom.Elements = append(sbom.Elements, pkg)
		if c.Supplier.ExternalID != "" {
			pkg.SuppliedBy = importedAgent(c.Supplier.ExternalID)
		}
		if c.Originator.ExternalID != "" {
			pkg.OriginatedBy = spdx.AgentList{importedAgent(c.Originator.ExternalID)}
		}
		for _, uri := range c.ExternalDependencies {
			rel := relate(pkg, spdx.RelationshipType_DependsOn)
			externalTargets["SPDXRef:"+rel] = uri
		}
		for _, ancestor := range c.Ancestors {
			// Each fork can have its own description of a common ancestor.
			ancestorCount++
			upstream, err := addPackage(ancestor, fmt.Sprintf("ancestor-%d", ancestorCount))
			if err != nil {
				return nil, err
			}
			relate(pkg, spdx.RelationshipType_DescendantOf, upstream)
		}
		for i, patch := range c.Patches {
			file := &spdx.File{
				ID:             fmt.Sprintf("%s-patch-%d", pkg.ID, i),
				Name:           patch.Name,
				Description:    patch.Description,
				Comment:        patch.Comment,
				PrimaryPurpose: spdx.SoftwarePurpose_Patch,
				VerifiedUsing:  spdxHashes(patch.Hashes),
			}
			if patch.URL != "" {
				file.ExternalRefs = spdx.ExternalRefList{&spdx.ExternalRef{
					Type: spdx.ExternalRefType_AltDownloadLocation, Locators: []string{patch.URL},
				}}
			}
			sbom.Elements = append(sbom.Elements, file)
			relate(pkg, spdx.RelationshipType_PatchedBy, file)
		}
		for _, l := range c.Licenses {
			license, err := licenses.element(l)
			if err != nil {
				return nil, fmt.Errorf("license of %s: %w", pkg.Name, err)
			}
			if license == nil {
				continue
			}
			kind := spdx.RelationshipType_HasDeclaredLicense
			if l.Concluded {
				kind = spdx.RelationshipType_HasConcludedLicense
			}
			relate(pkg, kind, license)
		}
		return pkg, nil
	}
	for _, c := range append([]Component{doc.Primary}, doc.Components...) {
		id := "Image"
		if c.Ref != doc.Primary.Ref {
			sum := sha256.Sum256([]byte(c.Ref))
			id = "Package-" + hex.EncodeToString(sum[:8])
		}
		pkg, err := addPackage(c, id)
		if err != nil {
			return nil, err
		}
		packages[c.Ref] = pkg
	}
	sbom.RootElements = spdx.ElementList{packages[doc.Primary.Ref]}
	for _, from := range sortedKeys(doc.Dependencies) {
		for _, to := range doc.Dependencies[from] {
			if packages[from] != nil && packages[to] != nil {
				relate(packages[from], spdx.RelationshipType_DependsOn, packages[to])
			}
		}
	}
	for _, external := range doc.ExternalDocuments {
		// Individual elements are referenced directly by the expression's
		// dictionary. Only a whole document needs a namespace prefix.
		if strings.HasPrefix(external.ID, "DocumentRef-") {
			d.NamespaceMaps = append(d.NamespaceMaps, &spdx.NamespaceMap{Prefix: external.ID, Namespace: spdx.URI(external.URI + "#")})
		}
		d.Imports = append(d.Imports, &spdx.ExternalMap{
			ExternalSpdxID: spdx.URI(external.URI),
			LocationHint:   spdx.URI(external.LocationHint),
			VerifiedUsing:  spdxHashes(external.Hashes),
		})
	}
	data, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	return encodeSPDX(data, namespace, "", nil, externalTargets)
}

func spdxPackage(c Component, id string) *spdx.Package {
	pkg := &spdx.Package{
		ID:               id,
		Name:             c.Name,
		Version:          c.Version,
		PrimaryPurpose:   spdxPurposes[c.Type],
		Description:      c.Description,
		SourceInfo:       spdxSourceInfo(c),
		PackageURL:       spdx.URI(c.PURL),
		DownloadLocation: spdx.URI(c.DownloadURL),
	}
	if c.Group != "" {
		pkg.Name = c.Group + "/" + pkg.Name
	}
	if c.Supplier.Name != "" {
		pkg.SuppliedBy = spdxAgent(c.Supplier, id+"-supplier")
	}
	if c.Originator.Name != "" {
		pkg.OriginatedBy = spdx.AgentList{spdxAgent(c.Originator, id+"-originator")}
	}
	for _, cpe := range c.CPEs {
		typ := spdx.ExternalIdentifierType_Cpe23
		if strings.HasPrefix(cpe, "cpe:/") {
			typ = spdx.ExternalIdentifierType_Cpe22
		}
		pkg.ExternalIdentifiers = append(pkg.ExternalIdentifiers, &spdx.ExternalIdentifier{Type: typ, Identifier: cpe})
	}
	pkg.VerifiedUsing = spdxHashes(c.Hashes)
	for _, external := range c.ExternalBOMs {
		if external.URL == "" {
			continue
		}
		mediaType := "application/spdx+json"
		if external.Format == "cyclonedx" {
			mediaType = "application/vnd.cyclonedx+json"
		}
		ref := &spdx.ExternalRef{
			Type:        spdx.ExternalRefType_ProductMetadata,
			ContentType: mediaType,
			Locators:    []string{external.URL},
		}
		if external.SHA256 != "" {
			ref.Comment = "sha256:" + external.SHA256
		} else if external.SHA1 != "" {
			ref.Comment = "sha1:" + external.SHA1
		}
		pkg.ExternalRefs = append(pkg.ExternalRefs, ref)
	}
	return pkg
}

func spdxHashes(hashes map[string]string) spdx.IntegrityMethodList {
	var methods spdx.IntegrityMethodList
	for _, algorithm := range sortedKeys(hashes) {
		if alg, ok := spdxChecksumAlgorithms[algorithm]; ok {
			methods = append(methods, &spdx.Hash{Algorithm: alg, Value: hashes[algorithm]})
		}
	}
	return methods
}

func spdxAgent(a Agent, id string) spdx.AnyAgent {
	var agent spdx.AnyAgent
	if a.Person {
		agent = &spdx.Person{ID: id, Name: a.Name}
	} else {
		agent = &spdx.Organization{ID: id, Name: a.Name}
	}
	if a.Email != "" {
		agent.SetExternalIdentifiers(spdx.ExternalIdentifierList{&spdx.ExternalIdentifier{
			Type: spdx.ExternalIdentifierType_Email, Identifier: a.Email,
		}})
	}
	if a.URL != "" {
		agent.SetExternalRefs(spdx.ExternalRefList{&spdx.ExternalRef{
			Type: spdx.ExternalRefType_AltWebPage, Locators: []string{a.URL},
		}})
	}
	return agent
}

// SPDXNamespace returns a namespace for a document, derived from what it
// describes so a rebuild produces the same document.
func SPDXNamespace(primaryRef string) string {
	return "https://spdx.org/spdxdocs/" + url.PathEscape(primaryRef)
}

// tools-golang serializes graph nodes and collection members in map order.
// Normalize the local IDs and sort both before hashing the contents. This
// makes a destination independent of the namespace of the original SBOM.
func encodeSPDX(data []byte, base, purl string, rename func(string) string, externalTargets map[string]string) ([]byte, error) {
	var graph struct {
		Context json.RawMessage  `json:"@context"`
		Nodes   []map[string]any `json:"@graph"`
	}
	if err := json.Unmarshal(data, &graph); err != nil {
		return nil, fmt.Errorf("parsing SPDX: %w", err)
	}
	var document map[string]any
	byID := make(map[string]map[string]any, len(graph.Nodes))
	for _, node := range graph.Nodes {
		if node["type"] == "SpdxDocument" {
			document = node
		}
		if id, ok := node["spdxId"].(string); ok {
			byID[id] = node
			if target := externalTargets[id]; target != "" {
				node["to"] = []any{target}
			}
		}
		if members, ok := node["element"].([]any); ok {
			sort.Slice(members, func(i, j int) bool { return fmt.Sprint(members[i]) < fmt.Sprint(members[j]) })
		}
	}
	// Follow the document's root SBOM to its image. Both may already
	// have absolute IDs when rewriting a previously generated SBOM.
	root := func(node map[string]any) map[string]any {
		ids, _ := node["rootElement"].([]any)
		if len(ids) != 1 {
			return nil
		}
		id, _ := ids[0].(string)
		return byID[id]
	}
	primary := root(root(document))
	if primary["type"] != "software_Package" {
		return nil, fmt.Errorf("the SPDX document describes no image")
	}
	if rename != nil {
		for _, node := range []map[string]any{document, primary} {
			if name, ok := node["name"].(string); ok {
				node["name"] = rename(name)
			}
		}
		primary["software_packageUrl"] = purl
	}
	rebaseSPDX(graph.Nodes, document, base)
	nodeID := func(n map[string]any) string {
		if id, ok := n["spdxId"].(string); ok {
			return id
		}
		id, _ := n["@id"].(string)
		return id
	}
	sort.Slice(graph.Nodes, func(i, j int) bool { return nodeID(graph.Nodes[i]) < nodeID(graph.Nodes[j]) })
	content, err := json.Marshal(graph)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(content)
	rebaseSPDX(graph.Nodes, document, base+"-"+hex.EncodeToString(sum[:8]))
	return json.Marshal(graph)
}

// namespaceMap does not define JSON-LD prefixes. Give each local element
// an absolute IRI and rewrite the fields that link to it. Leave blank nodes,
// imported identifiers, license text and other literal values alone.
func rebaseSPDX(nodes []map[string]any, document map[string]any, namespace string) {
	previous, _ := document["spdxId"].(string)
	ids := make(map[string]string, len(nodes))
	for _, node := range nodes {
		id, ok := node["spdxId"].(string)
		if !ok {
			continue
		}
		local, ok := strings.CutPrefix(id, "SPDXRef:")
		if !ok {
			local, ok = strings.CutPrefix(id, previous+"#")
		}
		if ok {
			ids[id] = namespace + "#" + local
		}
	}
	document["spdxId"] = namespace
	namespaces, _ := document["namespaceMap"].([]any)
	for _, entry := range namespaces {
		if m, ok := entry.(map[string]any); ok && m["prefix"] == "SPDXRef" {
			m["namespace"] = namespace + "#"
		}
	}
	for _, node := range nodes {
		for _, key := range []string{"spdxId", "from", "to", "element", "rootElement", "suppliedBy", "originatedBy", "createdBy", "createdUsing"} {
			switch ref := node[key].(type) {
			case string:
				if id, ok := ids[ref]; ok {
					node[key] = id
				}
			case []any:
				for i, item := range ref {
					old, _ := item.(string)
					if id, ok := ids[old]; ok {
						ref[i] = id
					}
				}
			}
		}
		entries, _ := node["simplelicensing_customIdToUri"].([]any)
		for _, item := range entries {
			entry, _ := item.(map[string]any)
			old, _ := entry["value"].(string)
			if id, ok := ids[old]; ok {
				entry["value"] = id
			}
		}
	}
}
