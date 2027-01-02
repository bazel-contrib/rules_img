package bom

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	spdx "github.com/spdx/tools-golang/spdx/v3/v3_0"
)

const (
	maxSPDXExpressionBytes = 1 << 20
	maxSPDXLicenseBytes    = 16 << 20
	spdxLicensePrefix      = "https://spdx.org/licenses/"
)

type spdxImports map[string]spdx.ExternalMapList

func spdxImportsByURI(d *spdx.SpdxDocument) spdxImports {
	imports := make(spdxImports, len(d.Imports))
	for _, entry := range d.Imports {
		if uri := string(entry.GetExternalSpdxID()); uri != "" {
			imports[uri] = append(imports[uri], entry)
		}
	}
	return imports
}

// tools-golang needs a typed instance even for a reference to an imported
// element. On a failed decode, use only the document's import declarations
// from the first pass. The entire graph must decode successfully on retry.
func missingSPDXElements(data []byte, graph []any) map[string]any {
	var imports spdxImports
	for _, node := range graph {
		if d, ok := node.(*spdx.SpdxDocument); ok {
			imports = spdxImportsByURI(d)
			break
		}
	}
	var doc any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil
	}
	defined := map[string]bool{}
	refs := map[string]any{}
	var visit func(string, any)
	visit = func(field string, value any) {
		switch v := value.(type) {
		case []any:
			for _, item := range v {
				visit(field, item)
			}
		case map[string]any:
			id, _ := v["spdxId"].(string)
			if id == "" {
				id, _ = v["@id"].(string)
			}
			if imports[id] != nil || strings.HasPrefix(id, spdxLicensePrefix) {
				if v["type"] != nil || v["@type"] != nil {
					defined[id] = true
				} else {
					visit(field, id)
				}
			}
			for key, item := range v {
				if key == "@context" {
					continue
				}
				if key == "to" && (v["relationshipType"] == "hasDeclaredLicense" || v["relationshipType"] == "hasConcludedLicense") {
					key = "license"
				}
				visit(key, item)
			}
		case string:
			name, ok := strings.CutPrefix(v, spdxLicensePrefix)
			if ok && name != "" && !nonIDChars.MatchString(name) {
				// SPDX list identifiers need no explicit import.
				switch field {
				case "expandedlicensing_subjectAddition":
					refs[v] = &spdx.ListedLicenseException{ID: v, Name: name}
				case "dataLicense", "license", "to", "expandedlicensing_member",
					"expandedlicensing_subjectLicense", "expandedlicensing_subjectExtendableLicense":
					if refs[v] == nil {
						refs[v] = &spdx.ListedLicense{ID: v, Name: name}
					}
				}
				return
			}
			if imports[v] == nil {
				return
			}
			switch field {
			case "expandedlicensing_subjectAddition":
				refs[v] = &spdx.CustomLicenseAddition{ID: v}
			case "dataLicense", "license", "expandedlicensing_member",
				"expandedlicensing_subjectLicense", "expandedlicensing_subjectExtendableLicense":
				refs[v] = &spdx.CustomLicense{ID: v}
			case "suppliedBy", "originatedBy", "createdBy":
				refs[v] = &spdx.Agent{ID: v}
			case "createdUsing":
				refs[v] = &spdx.Tool{ID: v}
			case "definingArtifact":
				refs[v] = &spdx.File{ID: v}
			case "from", "to", "element", "rootElement", "subject":
				if refs[v] == nil {
					// A generic relationship target need not be a package.
					refs[v] = &spdx.IndividualElement{ID: v}
				}
			}
		}
	}
	visit("", doc)
	for id := range defined {
		delete(refs, id)
	}
	return refs
}

// Document.FromJSON replaces the document's element list with just the
// top-level graph nodes. Use the same JSON-LD decoder before that step so
// embedded elements and references to them are both available.
func spdxGraph(data []byte) (*spdx.SpdxDocument, spdx.ElementList, map[string]any, error) {
	ctx := spdx.NewDocument(spdx.ProfileIdentifierType_Software, "", nil, nil).LDContext
	var external map[string]any
	graph, err := ctx.FromJSON(bytes.NewReader(data))
	if err != nil {
		external = missingSPDXElements(data, graph)
		if len(external) > 0 {
			ctx.Register("", nil, slices.Collect(maps.Values(external))...)
			graph, err = ctx.FromJSON(bytes.NewReader(data))
		}
	}
	if err != nil {
		return nil, nil, nil, err
	}
	var doc *spdx.SpdxDocument
	var elements spdx.ElementList
	seen := map[string]bool{}
	add := func(e spdx.AnyElement) {
		if e != nil && !seen[e.GetID()] {
			seen[e.GetID()] = true
			elements = append(elements, e)
		}
	}
	for _, node := range graph {
		if d, ok := node.(*spdx.SpdxDocument); ok && doc == nil {
			doc = d
		}
		if e, ok := node.(spdx.AnyElement); ok {
			add(e)
		}
	}
	if doc == nil {
		return nil, nil, nil, fmt.Errorf("no SPDX document found")
	}
	// Follow each element once, including when a collection refers to itself.
	for i := 0; i < len(elements); i++ {
		switch e := elements[i].(type) {
		case spdx.AnyElementCollection:
			for _, member := range e.GetElements() {
				add(member)
			}
			for _, root := range e.GetRootElements() {
				add(root)
			}
		case spdx.AnyRelationship:
			add(e.GetFrom())
			for _, to := range e.GetTo() {
				add(to)
			}
		case interface{ GetMembers() spdx.LicenseInfoList }:
			for _, member := range e.GetMembers() {
				add(member)
			}
		case *spdx.OrLaterOperator:
			add(e.SubjectLicense)
		case *spdx.WithAdditionOperator:
			add(e.SubjectExtendableLicense)
			add(e.SubjectAddition)
		}
	}
	// Keep the allocation of license IDs and the order of statements,
	// patches and ancestors stable regardless of graph order.
	slices.SortFunc(elements, func(a, b spdx.AnyElement) int { return strings.Compare(a.GetID(), b.GetID()) })
	return doc, elements, external, nil
}

// readSPDX3 reads the software SBOM of a base image or index child. Resolve
// links by ID, since graph order has no meaning in JSON-LD.
func readSPDX3(data []byte) (*Imported, error) {
	d, elements, external, err := spdxGraph(data)
	if err != nil {
		return nil, fmt.Errorf("parsing SPDX 3: %w", err)
	}
	out := &Imported{
		Format:       "spdx",
		Reference:    ExternalBOM{Format: "spdx", URL: d.ID},
		Dependencies: map[string][]string{},
	}
	hash, _ := Checksums([]byte(d.ID))
	scope := hash[:12]
	roots := map[string]bool{}
	pending := slices.Clone(d.RootElements)
	for i := 0; i < len(pending); i++ {
		root := pending[i]
		if roots[root.GetID()] {
			continue
		}
		roots[root.GetID()] = true
		if collection, ok := root.(spdx.AnyElementCollection); ok {
			pending = append(pending, collection.GetRootElements()...)
		}
	}
	licenseIDs := map[string]string{}
	used := licenseIDSet{}
	define := func(uri, prefix, name, text string) {
		// Different URIs can share a tail, and the expression can use
		// an alias. Give each definition one local ID for all its uses.
		tail := strings.TrimPrefix(uri[strings.LastIndexAny(uri, "#/:")+1:], prefix)
		if tail == "" {
			tail = "custom"
		}
		id := used.allocate(prefix + nonIDChars.ReplaceAllString(tail, "-"))
		licenseIDs[uri] = id
		out.ExtractedLicenses = append(out.ExtractedLicenses, ExtractedLicense{ID: scopeLicenseRefs(id, scope), Name: name, Text: text})
	}
	packages := map[string]*Component{}
	aliases := map[string]string{}
	imports := spdxImportsByURI(d)
	// A direct license relationship has no dictionary key. Allocate one
	// for its URI so it can also appear in an inherited expression.
	for uri, target := range external {
		switch target.(type) {
		case *spdx.CustomLicense:
			aliases[uri] = "LicenseRef-external"
		case *spdx.CustomLicenseAddition:
			aliases[uri] = "AdditionRef-external"
		}
	}
	for _, element := range elements {
		if external[element.GetID()] != nil {
			continue
		}
		switch e := element.(type) {
		case *spdx.Package:
			c := fromSPDX3(e, scope, imports)
			packages[e.ID] = &c
		case *spdx.CustomLicense:
			define(e.ID, "LicenseRef-", e.Name, e.Text)
		case *spdx.CustomLicenseAddition:
			define(e.ID, "AdditionRef-", e.Name, e.AdditionText)
		case *spdx.LicenseExpression:
			for _, entry := range e.CustomIdToUris {
				key := entry.GetKey()
				if strings.HasPrefix(key, "LicenseRef-") || strings.HasPrefix(key, "AdditionRef-") {
					aliases[entry.GetValue()] = key
				}
			}
		}
	}
	// Children of an index can use different DocumentRef prefixes for
	// the same URI. Keep every prefix referenced by their expressions.
	prefixes := map[string][]string{}
	for _, ns := range d.NamespaceMaps {
		if strings.HasPrefix(ns.GetPrefix(), "DocumentRef-") {
			uri := strings.TrimSuffix(string(ns.GetNamespace()), "#")
			prefixes[uri] = append(prefixes[uri], ns.GetPrefix())
		}
	}
	for _, uri := range sortedKeys(imports) {
		entries := imports[uri]
		ids := prefixes[uri]
		if len(ids) == 0 && aliases[uri] != "" {
			// An imported element can be the target of a license dictionary
			// without a DocumentRef prefix. Reserve its own expression ID.
			if licenseIDs[uri] != "" {
				continue
			}
			licenseIDs[uri] = used.allocate(aliases[uri])
			ids = []string{licenseIDs[uri]}
		}
		// Our writer emits an import per prefix. Other producers may share
		// one import across all the prefixes of the same document.
		var doc ExternalDocument
		for i := range max(len(entries), len(ids)) {
			if i < len(entries) {
				doc = ExternalDocument{
					URI:          uri,
					LocationHint: string(entries[i].GetLocationHint()),
					Hashes:       fromSPDXHashes(entries[i].GetVerifiedUsing()),
				}
			}
			if i < len(ids) {
				doc.ID = scopeLicenseRefs(ids[i], scope)
			}
			out.ExternalDocuments = append(out.ExternalDocuments, doc)
		}
	}
	ancestors := map[string][]string{}
	seenAncestry := map[[2]string]bool{}
	historical := map[string]bool{}
	dependencies := map[string][]string{}
	expressions := map[string]string{}
	licenseBytes := 0
	for _, r := range elements.Relationships() {
		source := r.GetFrom().GetID()
		from := packages[source]
		if from == nil {
			continue
		}
		for _, to := range r.GetTo() {
			switch r.GetType() {
			case spdx.RelationshipType_DependsOn, spdx.RelationshipType_Contains, spdx.RelationshipType_HasStaticLink, spdx.RelationshipType_HasDynamicLink:
				if packages[to.GetID()] != nil {
					dependencies[source] = append(dependencies[source], to.GetID())
				} else if external[to.GetID()] != nil {
					from.ExternalDependencies = append(from.ExternalDependencies, to.GetID())
				}
			case spdx.RelationshipType_DescendantOf, spdx.RelationshipType_AncestorOf:
				if packages[to.GetID()] == nil {
					continue
				}
				child, parent := source, to.GetID()
				if r.GetType() == spdx.RelationshipType_AncestorOf {
					child, parent = parent, child
				}
				// A document can describe the same edge in both directions.
				edge := [2]string{child, parent}
				if !seenAncestry[edge] {
					seenAncestry[edge] = true
					ancestors[child] = append(ancestors[child], parent)
					historical[parent] = true
				}
			case spdx.RelationshipType_PatchedBy:
				patch := Patch{Name: to.GetName(), Description: to.GetDescription(), Comment: to.GetComment(), Hashes: fromSPDXHashes(to.GetVerifiedUsing())}
				switch target := to.(type) {
				case *spdx.Package:
					historical[target.ID] = true
					patch.URL = string(target.DownloadLocation)
				case *spdx.File:
				default:
					continue
				}
				for _, ref := range to.GetExternalRefs() {
					if patch.URL == "" && ref.GetType() == spdx.ExternalRefType_AltDownloadLocation && len(ref.GetLocators()) > 0 {
						patch.URL = ref.GetLocators()[0]
					}
				}
				from.Patches = append(from.Patches, patch)
			case spdx.RelationshipType_HasDeclaredLicense, spdx.RelationshipType_HasConcludedLicense:
				// Expand a shared license once, but charge every use since
				// the output repeats the text for each package.
				expr, seen := expressions[to.GetID()]
				if !seen {
					raw, err := spdxExpression(to, licenseIDs)
					if err != nil {
						return nil, err
					}
					expr = scopeLicenseRefs(raw, scope)
					expressions[to.GetID()] = expr
				}
				if expr != "" && expr != "NOASSERTION" {
					licenseBytes += len(expr)
					if licenseBytes > maxSPDXLicenseBytes {
						return nil, fmt.Errorf("SPDX license expressions too large across packages")
					}
					license := License{Expression: expr, Concluded: r.GetType() == spdx.RelationshipType_HasConcludedLicense}
					if license.Concluded {
						from.Licenses = slices.Insert(from.Licenses, 0, license)
					} else {
						from.Licenses = append(from.Licenses, license)
					}
				}
			}
		}
	}
	// An ancestor or patch is installed only if it is a root or reachable
	// from an installed package. Dependencies between ancestors alone don't count.
	ids := sortedKeys(packages)
	installed := map[string]bool{}
	var queue []string
	for _, id := range ids {
		if roots[id] || !historical[id] {
			installed[id] = true
			queue = append(queue, id)
		}
	}
	for i := 0; i < len(queue); i++ {
		id := queue[i]
		from := packages[id].Ref
		for _, to := range dependencies[id] {
			out.Dependencies[from] = append(out.Dependencies[from], packages[to].Ref)
			if !installed[to] {
				installed[to] = true
				queue = append(queue, to)
			}
		}
	}
	if err := linkAncestors(packages, ancestors, func(id string) bool { return installed[id] }); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if roots[id] {
			if out.Reference.DescribedID == "" {
				out.Reference.DescribedID = id
			}
			out.Described = append(out.Described, *packages[id])
		} else if installed[id] {
			out.Components = append(out.Components, *packages[id])
		}
	}
	return out, nil
}

func fromSPDX3(pkg *spdx.Package, scope string, imports spdxImports) Component {
	c := Component{
		PURL:        string(pkg.PackageURL),
		Type:        TypeLibrary,
		Name:        pkg.Name,
		Version:     pkg.Version,
		Description: pkg.Description,
		DownloadURL: string(pkg.DownloadLocation),
		Source:      sourceFromSPDX(pkg.SourceInfo),
	}
	for typ, purpose := range spdxPurposes {
		if pkg.PrimaryPurpose == purpose {
			c.Type = typ
		}
	}
	if pkg.SuppliedBy != nil {
		c.Supplier = fromSPDXAgent(pkg.SuppliedBy, imports)
	}
	if len(pkg.OriginatedBy) > 0 {
		c.Originator = fromSPDXAgent(pkg.OriginatedBy[0], imports)
	}
	for _, ref := range pkg.ExternalIdentifiers {
		switch ref.GetType() {
		case spdx.ExternalIdentifierType_Cpe22, spdx.ExternalIdentifierType_Cpe23:
			c.CPEs = append(c.CPEs, ref.GetIdentifier())
		case spdx.ExternalIdentifierType_PackageURL:
			if c.PURL == "" {
				c.PURL = ref.GetIdentifier()
			}
		}
	}
	c.Ref = c.PURL
	if c.Ref == "" {
		c.Ref = "spdx:" + scope + ":" + pkg.ID
	}
	c.Hashes = fromSPDXHashes(pkg.VerifiedUsing)
	for _, ref := range pkg.ExternalRefs {
		var format string
		switch ref.GetContentType() {
		case "application/spdx+json":
			format = "spdx"
		case "application/vnd.cyclonedx+json":
			format = "cyclonedx"
		default:
			continue
		}
		for _, url := range ref.GetLocators() {
			external := ExternalBOM{Format: format, URL: url}
			algorithm, value, _ := strings.Cut(ref.GetComment(), ":")
			switch algorithm {
			case "sha256":
				external.SHA256 = value
			case "sha1":
				external.SHA1 = value
			}
			c.ExternalBOMs = append(c.ExternalBOMs, external)
		}
	}
	return c
}

// supply_chain_tools uses the expanded licensing profile: operators and
// their operands are elements of the graph, not an expression string.
func spdxExpression(root spdx.AnyElement, licenseIDs map[string]string) (string, error) {
	var out strings.Builder
	path := map[string]bool{}
	var write func(spdx.AnyElement) bool
	write = func(node spdx.AnyElement) bool {
		// Reject cycles and bound the expansion of shared subgraphs in a
		// registry-supplied document.
		if node == nil || path[node.GetID()] || out.Len() > maxSPDXExpressionBytes {
			return false
		}
		path[node.GetID()] = true
		defer delete(path, node.GetID())
		var members spdx.LicenseInfoList
		var op string
		switch l := node.(type) {
		case *spdx.LicenseExpression:
			refs := map[string]string{}
			for _, entry := range l.CustomIdToUris {
				refs[entry.GetKey()] = licenseIDs[entry.GetValue()]
			}
			expression := replaceLicenseRefs(l.LicenseExpression, refs)
			if node != root && strings.ContainsAny(expression, " \t\n\r") {
				expression = "(" + expression + ")"
			}
			out.WriteString(expression)
		case *spdx.ListedLicense, *spdx.ListedLicenseException:
			out.WriteString(strings.TrimPrefix(node.GetID(), spdxLicensePrefix))
		case *spdx.CustomLicense, *spdx.CustomLicenseAddition:
			id := licenseIDs[node.GetID()]
			if id == "" {
				return false
			}
			out.WriteString(id)
		case *spdx.IndividualLicensingInfo:
			if l.ID != spdx.IndividualLicensingInfo_NoneLicense.GetID() {
				return false
			}
			out.WriteString("NONE")
		case *spdx.OrLaterOperator:
			if !write(l.SubjectLicense) {
				return false
			}
			out.WriteString("+")
		case *spdx.WithAdditionOperator:
			if !write(l.SubjectExtendableLicense) {
				return false
			}
			out.WriteString(" WITH ")
			return write(l.SubjectAddition)
		case *spdx.ConjunctiveLicenseSet:
			members, op = l.Members, " AND "
		case *spdx.DisjunctiveLicenseSet:
			members, op = l.Members, " OR "
		default:
			return false
		}
		if op != "" {
			if node != root {
				out.WriteByte('(')
			}
			for i, member := range members {
				if i > 0 {
					out.WriteString(op)
				}
				if !write(member) {
					return false
				}
			}
			if node != root {
				out.WriteByte(')')
			}
		}
		return true
	}
	ok := write(root)
	if out.Len() > maxSPDXExpressionBytes {
		return "", fmt.Errorf("SPDX license expression too large at %s", root.GetID())
	}
	if !ok {
		return "", nil
	}
	return out.String(), nil
}

func fromSPDXAgent(a spdx.AnyAgent, imports spdxImports) Agent {
	_, person := a.(*spdx.Person)
	agent := Agent{Name: a.GetName(), Person: person}
	if agent.Name == "" && imports[a.GetID()] != nil {
		agent.ExternalID = a.GetID()
	}
	for _, identifier := range a.GetExternalIdentifiers() {
		if identifier.GetType() == spdx.ExternalIdentifierType_Email {
			agent.Email = identifier.GetIdentifier()
		}
	}
	for _, ref := range a.GetExternalRefs() {
		if ref.GetType() == spdx.ExternalRefType_AltWebPage && len(ref.GetLocators()) > 0 {
			agent.URL = ref.GetLocators()[0]
		}
	}
	return agent
}

func fromSPDXHashes(methods spdx.IntegrityMethodList) map[string]string {
	var hashes map[string]string
	for _, method := range methods {
		if h, ok := method.(*spdx.Hash); ok {
			for name, algorithm := range spdxChecksumAlgorithms {
				if h.Algorithm == algorithm {
					if hashes == nil {
						hashes = map[string]string{}
					}
					hashes[name] = h.Value
					break
				}
			}
		}
	}
	return hashes
}

// A registry-supplied graph may contain cycles or share subgraphs. Bound
// expansion into the nested trees required by CycloneDX.
func linkAncestors(packages map[string]*Component, parents map[string][]string, include func(string) bool) error {
	if len(parents) == 0 {
		return nil
	}
	const maxAncestors = 1 << 16
	type size struct{ count, licenseBytes int }
	sizes := map[string]size{}
	var link func(string) error
	link = func(id string) error {
		if s, seen := sizes[id]; seen {
			if s.count == 0 {
				return fmt.Errorf("cycle in SPDX ancestry at %s", id)
			}
			return nil
		}
		sizes[id] = size{}
		s := size{count: 1}
		for _, l := range packages[id].Licenses {
			s.licenseBytes += len(l.Expression)
		}
		for _, parent := range parents[id] {
			if err := link(parent); err != nil {
				return err
			}
			s.count += sizes[parent].count
			if s.count > maxAncestors {
				return fmt.Errorf("SPDX ancestry too large at %s", id)
			}
			s.licenseBytes += sizes[parent].licenseBytes
			if s.licenseBytes > maxSPDXLicenseBytes {
				return fmt.Errorf("SPDX license expressions too large in ancestry at %s", id)
			}
			packages[id].Ancestors = append(packages[id].Ancestors, *packages[parent])
		}
		sizes[id] = s
		return nil
	}
	// Each included package renders its entire history, even if it shares
	// every ancestor with other packages. Count those copies too.
	var total size
	for id := range packages {
		if err := link(id); err != nil {
			return err
		}
		if include(id) {
			total.count += sizes[id].count - 1
			if total.count > maxAncestors {
				return fmt.Errorf("SPDX ancestry too large across packages")
			}
			total.licenseBytes += sizes[id].licenseBytes
			if total.licenseBytes > maxSPDXLicenseBytes {
				return fmt.Errorf("SPDX license expressions too large across packages and ancestry")
			}
		}
	}
	return nil
}
