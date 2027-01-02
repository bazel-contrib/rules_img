// Package bom is a format-neutral model of an SBOM, with readers for Bazel
// package metadata and for existing CycloneDX and SPDX documents, and writers
// for both formats. Base image SBOMs can be inherited across formats because
// both sides go through this model.
package bom

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	supplychain "github.com/bazel-contrib/supply-chain/lib/supplychain-go"
	packageurl "github.com/package-url/packageurl-go"
)

// Component types, named after CycloneDX's.
const (
	TypeApplication     = "application"
	TypeContainer       = "container"
	TypeFile            = "file"
	TypeFramework       = "framework"
	TypeLibrary         = "library"
	TypeOperatingSystem = "operating-system"
)

// License of a component: exactly one of the fields is set.
type License struct {
	// Expression is an SPDX license expression (possibly a single identifier).
	Expression string
	// Name names a license that has no SPDX identifier, and Text is its text,
	// if known.
	Name, Text string
	// Attribute is the license of a Bazel package, rendered with full fidelity
	// (including the text of custom licenses).
	Attribute *supplychain.LicenseAttribute
	// Concluded tells that the license is one that was concluded (SPDX's
	// licenseConcluded) rather than declared by the package's authors.
	Concluded bool
}

// ExternalBOM refers to another SBOM that describes a component.
type ExternalBOM struct {
	// Format of the referenced document: "cyclonedx" or "spdx".
	Format string
	// URL identifies the document: a CycloneDX BOM-Link (urn:cdx:<serial>/<version>)
	// or an SPDX document namespace.
	URL string
	// SHA256 and SHA1 of the referenced document's bytes.
	SHA256, SHA1 string
	// DescribedID is the SPDX identifier of the element the referenced SPDX
	// document describes, or the bom-ref of a CycloneDX document's subject.
	DescribedID string
	// Artifact is the digest of the OCI artifact carrying the document, if known.
	Artifact string
	// Comment describes the reference. It is generated from Format and Artifact
	// if empty; references read from an imported SBOM keep their own.
	Comment string
	// OmitComment leaves the CycloneDX reference without a comment.
	OmitComment bool
}

// ExtractedLicense is an SPDX license that is not on the SPDX license list.
type ExtractedLicense struct {
	ID, Name, Text string
}

// ExternalDocument is an SPDX document or an individual imported element.
type ExternalDocument struct {
	// ID is a DocumentRef-... prefix for a whole document, or the
	// LicenseRef-... or AdditionRef-... token mapped to an external element.
	// References directly by URI have no local ID.
	ID           string
	URI          string
	LocationHint string
	Hashes       map[string]string
}

// Agent is a supplier or originator. SPDX distinguishes people from organizations.
type Agent struct {
	Name, URL, Email string
	Person           bool
	// ExternalID is the IRI of an imported SPDX agent with no local definition.
	ExternalID string
}

// Patch describes a modification to a package. A local patch is identified
// by its name, repository-relative path and hashes, without embedding its contents.
type Patch struct {
	Name, Type, URL, Description, Comment string
	Resolves                              []string
	Hashes                                map[string]string
}

func (p Patch) equal(other Patch) bool {
	return p.Name == other.Name && p.Type == other.Type && p.URL == other.URL &&
		p.Description == other.Description && p.Comment == other.Comment &&
		slices.Equal(p.Resolves, other.Resolves) && maps.Equal(p.Hashes, other.Hashes)
}

// Component is a package, an image, an operating system, ...
type Component struct {
	// Ref identifies the component within the document (a CycloneDX bom-ref).
	Ref  string
	Type string
	// Group is the CycloneDX group (for example a Maven group id), if any.
	Group      string
	Name       string
	Version    string
	PURL       string
	CPEs       []string
	Licenses   []License
	Supplier   Agent
	Originator Agent
	// Ancestors are the upstream packages this component derives from.
	// They are separate from dependencies installed in the image.
	Ancestors     []Component
	Patches       []Patch
	PedigreeNotes string
	Description   string
	DownloadURL   string
	// Hashes maps CycloneDX hash algorithm names ("SHA-256", ...) to hex values.
	Hashes       map[string]string
	ExternalBOMs []ExternalBOM
	// ExternalDependencies are imported SPDX targets outside the local inventory.
	ExternalDependencies []string
	// Source is the source package of an operating system package, if an
	// SBOM it was read from names it (see sourceOf for the others).
	Source SourcePackage
}

// Document is an SBOM.
type Document struct {
	// Primary is what the document describes: the image.
	Primary    Component
	Components []Component
	// Dependencies maps a component's Ref to the Refs it depends on (or contains).
	Dependencies map[string][]string
	// ExtractedLicenses are referenced by LicenseRef-... identifiers in license
	// expressions inherited from SPDX documents.
	ExtractedLicenses []ExtractedLicense
	// ExternalDocuments are imports from inherited SPDX documents.
	ExternalDocuments []ExternalDocument
	Created           time.Time
	// OmitCycloneDXDependencies leaves the dependency graph out of the
	// CycloneDX document (an index SBOM that only lists its manifests).
	OmitCycloneDXDependencies bool
}

// Builder assembles a Document, keeping component references unique.
type Builder struct {
	doc  Document
	refs map[string]bool
	deps map[string]map[string]bool
	// identities maps the identity of each component (see identity) to its Ref,
	// so Merge finds a component that another source describes too.
	identities map[string]string
}

// NewBuilder starts a document describing primary.
func NewBuilder(primary Component, created time.Time) *Builder {
	return &Builder{
		doc:        Document{Primary: primary, Dependencies: map[string][]string{}, Created: created},
		refs:       map[string]bool{primary.Ref: true},
		deps:       map[string]map[string]bool{},
		identities: map[string]string{},
	}
}

// Add adds a component, unless one with the same Ref is already present. It
// reports whether the component was added.
func (b *Builder) Add(c Component) bool {
	if c.Ref == "" || b.refs[c.Ref] {
		return false
	}
	b.refs[c.Ref] = true
	b.doc.Components = append(b.doc.Components, c)
	if id := identity(c); id != "" {
		if _, seen := b.identities[id]; !seen {
			b.identities[id] = c.Ref
		}
	}
	return true
}

// Merge adds a component, or, if the document already has one that is the same
// package (by package URL, see identity) or has the same Ref, completes that one
// with what c knows and it doesn't. It returns the Ref of the component in the
// document.
//
// The component added first wins where both say something different: its Ref,
// name, type and licenses are kept. Package URLs, CPEs, hashes and references to
// other SBOMs are combined.
//
// A component with the same Ref as one in the document, but a different
// identity (another package that two SBOMs happen to give the same local
// Ref), is a component of its own: it gets a Ref that is unique in the
// document, which Merge returns.
func (b *Builder) Merge(c Component) string {
	if c.Ref == "" {
		return ""
	}
	existing := b.Find(c)
	if existing == "" {
		b.Add(c)
		return c.Ref
	}
	into := b.Component(existing)
	if into == nil {
		return existing
	}
	if id, intoID := identity(c), identity(*into); id != "" && intoID != "" && id != intoID {
		c.Ref = b.uniqueRef(c.Ref)
		b.Add(c)
		return c.Ref
	}
	mergeInto(into, c)
	// A package URL the component only now has makes it the one a later
	// component with that package URL is merged into, unless another one
	// already is.
	if id := identity(*into); id != "" {
		if _, seen := b.identities[id]; !seen {
			b.identities[id] = existing
		}
	}
	return existing
}

// uniqueRef returns ref, or ref with a suffix, so that no component of the
// document has it.
func (b *Builder) uniqueRef(ref string) string {
	if !b.refs[ref] {
		return ref
	}
	for i := 2; ; i++ {
		if candidate := fmt.Sprintf("%s-%d", ref, i); !b.refs[candidate] {
			return candidate
		}
	}
}

// Remove removes a component, and the dependencies from and to it. The
// primary component can't be removed.
func (b *Builder) Remove(ref string) {
	if !b.refs[ref] || ref == b.doc.Primary.Ref {
		return
	}
	delete(b.refs, ref)
	b.doc.Components = slices.DeleteFunc(b.doc.Components, func(c Component) bool { return c.Ref == ref })
	for id, r := range b.identities {
		if r == ref {
			delete(b.identities, id)
		}
	}
	delete(b.deps, ref)
	for _, tos := range b.deps {
		delete(tos, ref)
	}
}

// Find returns the Ref of the component in the document that Merge would merge
// c into, or "" if there is none.
func (b *Builder) Find(c Component) string {
	// The same package first: its Ref may well be taken by another one.
	if id := identity(c); id != "" {
		if ref, ok := b.identities[id]; ok {
			return ref
		}
	}
	if b.refs[c.Ref] {
		return c.Ref
	}
	return ""
}

func mergeInto(into *Component, c Component) {
	// A package may also appear in a fork's history. Keep that snapshot
	// intact when merging into either the installed package or the fork.
	if len(c.Hashes) > 0 {
		into.Hashes = maps.Clone(into.Hashes)
	}
	// Appends must allocate their own storage if the slices are shared.
	into.CPEs = slices.Clip(into.CPEs)
	into.Patches = slices.Clip(into.Patches)
	into.ExternalBOMs = slices.Clip(into.ExternalBOMs)
	into.ExternalDependencies = slices.Clip(into.ExternalDependencies)
	fill := func(field *string, value string) {
		if *field == "" {
			*field = value
		}
	}
	fill(&into.Type, c.Type)
	fill(&into.Group, c.Group)
	fill(&into.Name, c.Name)
	fill(&into.Version, c.Version)
	fill(&into.PURL, c.PURL)
	mergeAgent := func(dst *Agent, src Agent) {
		if dst.Name == "" && (dst.ExternalID == "" || src.Name != "") {
			*dst = src
		} else if dst.Name == src.Name && dst.Person == src.Person {
			fill(&dst.URL, src.URL)
			fill(&dst.Email, src.Email)
		}
	}
	mergeAgent(&into.Supplier, c.Supplier)
	mergeAgent(&into.Originator, c.Originator)
	fill(&into.PedigreeNotes, c.PedigreeNotes)
	if len(c.Ancestors) > 0 {
		into.Ancestors = mergeAncestors(into.Ancestors, c.Ancestors)
	}
	for _, patch := range c.Patches {
		if !slices.ContainsFunc(into.Patches, patch.equal) {
			into.Patches = append(into.Patches, patch)
		}
	}
	fill(&into.Description, c.Description)
	fill(&into.DownloadURL, c.DownloadURL)
	// The source package: into's own, or else what c knows of it (a scan's
	// package URL names it in "upstream", which into's may lack).
	if source, _ := sourceOf(*into); source.Name == "" {
		if source, _ := sourceOf(c); source.Name != "" {
			into.Source = source
		}
	}
	if len(into.Licenses) == 0 {
		into.Licenses = c.Licenses
	}
	for _, cpe := range c.CPEs {
		if !slices.Contains(into.CPEs, cpe) {
			into.CPEs = append(into.CPEs, cpe)
		}
	}
	for algorithm, value := range c.Hashes {
		if into.Hashes == nil {
			into.Hashes = map[string]string{}
		}
		if _, ok := into.Hashes[algorithm]; !ok {
			into.Hashes[algorithm] = value
		}
	}
	for _, external := range c.ExternalBOMs {
		if !slices.ContainsFunc(into.ExternalBOMs, func(e ExternalBOM) bool { return e.URL == external.URL }) {
			into.ExternalBOMs = append(into.ExternalBOMs, external)
		}
	}
	for _, uri := range c.ExternalDependencies {
		if !slices.Contains(into.ExternalDependencies, uri) {
			into.ExternalDependencies = append(into.ExternalDependencies, uri)
		}
	}
}

// Merge histories only within the same descendant. Different forks can
// describe different parts of their common ancestor's history.
func mergeAncestors(into, ancestors []Component) []Component {
	// Reading a shared SPDX graph can leave forks sharing these slices.
	// Copy the branch we are enriching before changing any of its entries.
	into = slices.Clone(into)
	key := func(c Component) string {
		if c.PURL != "" {
			return identity(c)
		}
		return "ref:" + c.Ref
	}
	byID := make(map[string]int, len(into))
	for i, a := range into {
		byID[key(a)] = i
	}
	for _, a := range ancestors {
		id := key(a)
		if i, ok := byID[id]; ok {
			mergeInto(&into[i], a)
		} else {
			byID[id] = len(into)
			into = append(into, a)
		}
	}
	return into
}

// identity is what makes two components the same package, whichever source
// describes it: its package URL, without the qualifiers and subpath that only
// say where it came from or how it was found (keeping those that tell builds
// apart: the architecture and epoch of an operating system package), and with
// the names of the package types that are case-insensitive normalized. An
// operating system without a package URL is identified by its name and version.
// Other components have no identity, and are only merged by Ref.
func identity(c Component) string {
	if c.PURL == "" {
		if c.Type == TypeOperatingSystem && c.Name != "" {
			return "os:" + strings.ToLower(c.Name) + "@" + c.Version
		}
		return ""
	}
	purl, err := packageurl.FromString(c.PURL)
	if err != nil {
		return c.PURL
	}
	typ := strings.ToLower(purl.Type)
	namespace, name := purl.Namespace, purl.Name
	switch typ {
	case "pypi":
		name = pypiName(name)
		namespace = strings.ToLower(namespace)
	case "golang", "github", "npm", "deb", "apk", "alpm", "bitbucket", "composer", "hex", "huggingface":
		namespace, name = strings.ToLower(namespace), strings.ToLower(name)
	}
	if typ == "golang" {
		// The standard library has no namespace in some generators' URLs.
		namespace = strings.TrimSuffix(namespace, "/")
	}
	qualifiers := purl.Qualifiers.Map()
	// Each field is escaped, so that a decoded value containing a delimiter
	// can't make two package URLs look the same.
	escape := url.QueryEscape
	id := typ + "/" + escape(namespace) + "/" + escape(name) + "@" + escape(purl.Version)
	keys := []string{"arch", "epoch"}
	if typ == "maven" {
		// Artifacts of one Maven version (x86 and x64 DLLs, say): a jar
		// unless the type says otherwise.
		keys = append(keys, "classifier", "type")
		if qualifiers["type"] == "" {
			qualifiers["type"] = "jar"
		}
	}
	for _, key := range keys {
		value := qualifiers[key]
		if key == "epoch" && value == "0" {
			// An RPM without an epoch has epoch 0.
			value = ""
		}
		if value != "" {
			id += "&" + key + "=" + escape(value)
		}
	}
	return id
}

// FindSame returns the Ref of the component in the document that is the same
// package as c, or "" if there is none: Find, except that a component found by
// its Ref alone isn't the same package if both have an identity, and they
// differ.
func (b *Builder) FindSame(c Component) string {
	ref := b.Find(c)
	if ref == "" {
		return ""
	}
	if found := b.Component(ref); found != nil {
		if id, foundID := identity(c), identity(*found); id != "" && foundID != "" && id != foundID {
			return ""
		}
	}
	return ref
}

// pypiName normalizes a Python package name as PEP 503 does.
func pypiName(name string) string {
	name = strings.ToLower(name)
	var out strings.Builder
	dash := false
	for _, r := range name {
		if r == '-' || r == '_' || r == '.' {
			if !dash {
				out.WriteRune('-')
			}
			dash = true
			continue
		}
		dash = false
		out.WriteRune(r)
	}
	return out.String()
}

// Has reports whether a component with the given Ref is present.
func (b *Builder) Has(ref string) bool { return b.refs[ref] }

// Depend records that from depends on to.
func (b *Builder) Depend(from, to string) {
	if from == to || from == "" || to == "" {
		return
	}
	if b.deps[from] == nil {
		b.deps[from] = map[string]bool{}
	}
	b.deps[from][to] = true
}

// reachableFrom returns the Refs that from depends on, directly or not.
func (b *Builder) reachableFrom(from string) map[string]bool {
	reachable := map[string]bool{from: true}
	queue := []string{from}
	for len(queue) > 0 {
		ref := queue[0]
		queue = queue[1:]
		for to := range b.deps[ref] {
			if !reachable[to] {
				reachable[to] = true
				queue = append(queue, to)
			}
		}
	}
	return reachable
}

// Undepend removes the dependency of from on to, if there is one.
func (b *Builder) Undepend(from, to string) {
	delete(b.deps[from], to)
}

// AddExtractedLicenses adds the extracted licenses that are not present yet.
func (b *Builder) AddExtractedLicenses(licenses []ExtractedLicense) {
	seen := map[string]bool{}
	for _, l := range b.doc.ExtractedLicenses {
		seen[l.ID] = true
	}
	for _, l := range licenses {
		if !seen[l.ID] {
			seen[l.ID] = true
			b.doc.ExtractedLicenses = append(b.doc.ExtractedLicenses, l)
		}
	}
}

// AddExternalDocuments adds the external documents that are not present yet.
func (b *Builder) AddExternalDocuments(documents []ExternalDocument) {
	key := func(d ExternalDocument) string {
		if d.ID == "" {
			return d.URI
		}
		return d.ID
	}
	seen := map[string]bool{}
	for _, d := range b.doc.ExternalDocuments {
		seen[key(d)] = true
	}
	for _, d := range documents {
		if !seen[key(d)] {
			seen[key(d)] = true
			b.doc.ExternalDocuments = append(b.doc.ExternalDocuments, d)
		}
	}
}

// Primary returns the primary component, for modification.
func (b *Builder) Primary() *Component { return &b.doc.Primary }

// Component returns the component with the given Ref, for modification.
func (b *Builder) Component(ref string) *Component {
	if b.doc.Primary.Ref == ref {
		return &b.doc.Primary
	}
	for i := range b.doc.Components {
		if b.doc.Components[i].Ref == ref {
			return &b.doc.Components[i]
		}
	}
	return nil
}

// Document returns the assembled document, in a deterministic order.
func (b *Builder) Document() Document {
	doc := b.doc
	sort.SliceStable(doc.Components, func(i, j int) bool { return doc.Components[i].Ref < doc.Components[j].Ref })
	doc.Dependencies = map[string][]string{}
	for from, tos := range b.deps {
		if !b.refs[from] {
			continue
		}
		for to := range tos {
			if b.refs[to] {
				doc.Dependencies[from] = append(doc.Dependencies[from], to)
			}
		}
		sort.Strings(doc.Dependencies[from])
	}
	sort.Slice(doc.ExtractedLicenses, func(i, j int) bool { return doc.ExtractedLicenses[i].ID < doc.ExtractedLicenses[j].ID })
	return doc
}

// Checksums returns the hex SHA-256 and SHA-1 of data.
func Checksums(data []byte) (string, string) {
	s256 := sha256.Sum256(data)
	s1 := sha1.Sum(data)
	return hex.EncodeToString(s256[:]), hex.EncodeToString(s1[:])
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
