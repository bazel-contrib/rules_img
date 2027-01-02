package bom

import (
	"fmt"
	"strings"

	supplychain "github.com/bazel-contrib/supply-chain/lib/supplychain-go"
	packageurl "github.com/package-url/packageurl-go"

	"github.com/bazel-contrib/rules_img_sbom/internal/graph"
)

// AddBazelPackages adds the packages of a gather_metadata graph, whose root
// target is the image (the Builder's primary component), with the
// dependencies between them.
func AddBazelPackages(b *Builder, g graph.GraphConfig) error {
	classifications, err := graph.ComputeClassifications(g, true)
	if err != nil {
		return fmt.Errorf("classifying the package metadata graph: %w", err)
	}
	g = graph.NormalizeGraph(g)

	refOf := map[string]string{g.RootTarget: b.Primary().Ref}
	nodes := append(append([]graph.NodeConfig{}, classifications.Dependencies.Direct...), classifications.Dependencies.Transitive...)
	for _, node := range nodes {
		if node.MetadataFile == "" {
			continue
		}
		component, err := bazelComponent(node)
		if err != nil {
			return err
		}
		refOf[node.Label] = b.Merge(component)
	}
	for _, edge := range g.Edges {
		from, fromOK := refOf[edge.From]
		to, toOK := refOf[edge.To]
		if fromOK && toOK {
			b.Depend(from, to)
		}
	}
	return nil
}

func bazelComponent(node graph.NodeConfig) (Component, error) {
	metadata, err := supplychain.ReadPackageMetadataFromFile(node.MetadataFile)
	if err != nil {
		return Component{}, fmt.Errorf("reading package metadata %s of %s: %w", node.MetadataFile, node.Label, err)
	}
	component := bazelPackage(metadata.GetPURL())
	license, err := supplychain.GetLicenseAttribute(metadata)
	if err != nil {
		return Component{}, fmt.Errorf("reading the license of %s: %w", node.Label, err)
	}
	if license != nil {
		component.Licenses = []License{{Attribute: license}}
	}
	cpes, err := supplychain.GetCPEAttribute(metadata)
	if err != nil {
		return Component{}, fmt.Errorf("reading the CPEs of %s: %w", node.Label, err)
	}
	if cpes != nil {
		component.CPEs = *cpes
	}
	supplier, err := supplychain.GetSupplierAttribute(metadata)
	if err != nil {
		return Component{}, fmt.Errorf("reading the supplier of %s: %w", node.Label, err)
	}
	component.Supplier = bazelAgent(supplier)
	originator, err := supplychain.GetOriginatorAttribute(metadata)
	if err != nil {
		return Component{}, fmt.Errorf("reading the originator of %s: %w", node.Label, err)
	}
	component.Originator = bazelAgent(originator)
	integrity, err := supplychain.GetIntegrityAttribute(metadata)
	if err != nil {
		return Component{}, fmt.Errorf("reading the integrity of %s: %w", node.Label, err)
	}
	if integrity != nil {
		checksums, err := integrity.Checksums()
		if err != nil {
			return Component{}, fmt.Errorf("decoding the checksums of %s: %w", node.Label, err)
		}
		component.Hashes = bazelHashes(checksums)
	}
	patches, err := supplychain.GetPatchAttributes(metadata)
	if err != nil {
		return Component{}, fmt.Errorf("reading the patches of %s: %w", node.Label, err)
	}
	for _, patch := range patches {
		checksums, err := patch.Checksums()
		if err != nil {
			return Component{}, fmt.Errorf("decoding the checksums of patch %s of %s: %w", patch.Name(), node.Label, err)
		}
		component.Patches = append(component.Patches, Patch{
			Name: patch.Name(), Type: string(patch.Type), URL: patch.URL,
			Description: patch.Description, Comment: patch.FileComment(),
			Resolves: patch.Resolves, Hashes: bazelHashes(checksums),
		})
	}
	ancestors, err := supplychain.GetAncestorAttributes(metadata)
	if err != nil {
		return Component{}, fmt.Errorf("reading the ancestors of %s: %w", node.Label, err)
	}
	component.Ancestors, err = bazelAncestors(ancestors)
	if err != nil {
		return Component{}, fmt.Errorf("reading an ancestor of %s: %w", node.Label, err)
	}
	return component, nil
}

func bazelAgent(agent *supplychain.PackageAgent) Agent {
	if agent == nil {
		return Agent{}
	}
	return Agent{Name: agent.Name, Person: agent.Type == supplychain.PackageAgentTypePerson, URL: agent.URL, Email: agent.Email}
}

func bazelHashes(checksums []supplychain.Checksum) map[string]string {
	hashes := make(map[string]string, len(checksums))
	for _, checksum := range checksums {
		hashes[cycloneDXHashAlgorithm(strings.ToUpper(checksum.Algorithm))] = checksum.Hex
	}
	return hashes
}

func bazelAncestors(ancestors []*supplychain.AncestorAttribute) ([]Component, error) {
	var components []Component
	for _, a := range ancestors {
		purl, err := a.ParsedPURL()
		if err != nil {
			return nil, err
		}
		c := bazelPackage(purl)
		c.CPEs = a.CPE
		c.Supplier = bazelAgent(a.Supplier)
		c.Originator = bazelAgent(a.Originator)
		c.Ancestors, err = bazelAncestors(a.Ancestors)
		if err != nil {
			return nil, err
		}
		components = append(components, c)
	}
	return components, nil
}

func bazelPackage(purl packageurl.PackageURL) Component {
	name := purl.Name
	if purl.Namespace != "" {
		name = purl.Namespace + "/" + name
	}
	component := Component{
		Ref:     purl.String(),
		Type:    TypeLibrary,
		Name:    name,
		Version: purl.Version,
		PURL:    purl.String(),
	}
	if purl.Type == "docker" || purl.Type == "oci" {
		component.Type = TypeContainer
	}
	qualifiers := purl.Qualifiers.Map()
	for _, key := range []string{"download_url", "url_download"} {
		if value := strings.TrimSpace(qualifiers[key]); value != "" {
			component.DownloadURL = value
			break
		}
	}
	return component
}
