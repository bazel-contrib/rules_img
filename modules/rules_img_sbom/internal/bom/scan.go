package bom

import (
	"fmt"
	"strings"

	packageurl "github.com/package-url/packageurl-go"

	"github.com/bazel-contrib/rules_img_sbom/internal/layerscan"
)

// Layer is a layer of an image manifest, as the SBOM sees it.
type Layer struct {
	// Scan is the path of the layer's scan result (see layerscan), or "" if the
	// layer wasn't scanned.
	Scan string `json:"scan"`
	// Base says whether the layer is one of the base image's.
	Base bool `json:"base"`
}

// addLayerScans adds the packages the image's layers (bottom to top) were
// found to contain. A package found by files that a layer above replaces or
// deletes is left out: it was removed or replaced, and the scan of the layer
// that did so found what replaced it (an upgraded package's database lists the
// new version), unless that scan found the same package again; and so is a
// package of the base image's SBOM that was found that way. The packages of the base image's layers are part of the base
// image's component (baseRef), if there is one, and the others of the image's
// (primary). Packages that are already in the document (from Bazel package
// metadata or the base image's SBOM) are merged into those.
//
// A package of the base image's SBOM that another source (fromBazel) describes
// too isn't removed that way: only what the base image's SBOM contributed (its
// place in the base image) is.
//
// Operating system packages whose package URL names a distribution get the
// distribution of the image: the topmost layer that names one, else
// fallbackDistro.
func addLayerScans(b *Builder, layers []Layer, primary, baseRef string, inherited, fromBazel map[string]bool, fallbackDistro *layerscan.Distro) error {
	type scanned struct {
		result *layerscan.Result
		base   bool
	}
	var scans []scanned
	for _, layer := range layers {
		if layer.Scan == "" {
			continue
		}
		result, err := layerscan.Read(layer.Scan)
		if err != nil {
			return fmt.Errorf("reading the layer scan %s: %w", layer.Scan, err)
		}
		if result.Version != layerscan.Version {
			return fmt.Errorf("the layer scan %s has version %d, expected %d", layer.Scan, result.Version, layerscan.Version)
		}
		scans = append(scans, scanned{result: result, base: layer.Base})
	}

	// The topmost distribution whose release file the layers above leave in
	// place.
	distro, distroInBase := fallbackDistro, true
	above := layerscan.NewShadow()
	for i := len(scans) - 1; i >= 0; i-- {
		if d := scans[i].result.Distro; d != nil && (d.Path == "" || !above.Hides(d.Path)) {
			distro, distroInBase = d, scans[i].base
			break
		}
		above.Add(scans[i].result)
	}
	parentOf := func(base bool) string {
		if base && baseRef != "" {
			return baseRef
		}
		return primary
	}
	if distro != nil && distro.ID != "" && distro != fallbackDistro {
		ref := b.Merge(operatingSystemComponent(distro))
		b.Depend(parentOf(distroInBase), ref)
	}

	shadow := layerscan.NewShadow()
	found := map[string]bool{}
	stale := map[string]bool{}
	for i := len(scans) - 1; i >= 0; i-- {
		scan := scans[i]
		for _, p := range scan.result.Packages {
			c := scannedComponent(p, distro, scan.result.Layer.Digest)
			if !hidden(shadow, p.Locations) {
				ref := b.Merge(c)
				found[ref] = true
				b.Depend(parentOf(scan.base), ref)
				continue
			}
			ref := b.FindSame(c)
			switch {
			case ref == "":
			case found[ref]:
				// Still there: a layer above found the same package again
				// (rewriting the package database for another). It came with
				// this layer.
				b.Depend(parentOf(scan.base), ref)
			case inherited[ref]:
				// The base image's SBOM describes a package that a layer above
				// the base image removed or replaced (an upgrade).
				stale[ref] = true
			}
		}
		shadow.Add(scan.result)
	}
	for ref := range stale {
		switch {
		case found[ref]:
		case fromBazel[ref]:
			if baseRef != "" {
				b.Undepend(baseRef, ref)
			}
		default:
			b.Remove(ref)
		}
	}
	return nil
}

func hidden(shadow *layerscan.Shadow, locations []string) bool {
	if len(locations) == 0 {
		return false
	}
	for _, location := range locations {
		if !shadow.Hides(location) {
			return false
		}
	}
	return true
}

func operatingSystemComponent(distro *layerscan.Distro) Component {
	c := Component{
		Ref:         "os:" + distro.ID + "@" + distro.VersionID,
		Type:        TypeOperatingSystem,
		Name:        distro.ID,
		Version:     distro.VersionID,
		Description: distro.PrettyName,
	}
	if distro.CPEName != "" {
		c.CPEs = []string{distro.CPEName}
	}
	return c
}

func scannedComponent(p layerscan.Package, distro *layerscan.Distro, layerDigest string) Component {
	purl := p.PURL
	if purl == "" && p.PURLTemplate != nil {
		purl = layerscan.FillPURL(*p.PURLTemplate, distro)
	}
	if purl == "" {
		purl = p.PURLFallback
	}
	c := Component{
		Ref:     purl,
		Type:    p.Kind,
		Name:    p.Name,
		Version: p.Version,
		PURL:    purl,
		CPEs:    p.CPEs,
	}
	if person, ok := strings.CutPrefix(p.Supplier, "Person: "); ok {
		c.Supplier = Agent{Name: person, Person: true}
	} else {
		c.Supplier.Name = strings.TrimPrefix(p.Supplier, "Organization: ")
	}
	if c.Type == "" {
		c.Type = TypeLibrary
	}
	if c.Ref == "" {
		// Without a package URL, a package is identified by what was found:
		// its type, name and version, and where (a binary without version
		// information, say).
		c.Ref = "scan:" + p.Type + ":" + p.Name + "@" + p.Version
		if p.Version == "" && len(p.Locations) > 0 {
			c.Ref += ":" + strings.Join(p.Locations, ",")
		}
		if layerDigest != "" && p.Version == "" && len(p.Locations) == 0 {
			c.Ref += ":" + layerDigest
		}
	}
	for _, l := range p.Licenses {
		switch {
		case l.Expression != "":
			c.Licenses = append(c.Licenses, License{Expression: l.Expression})
		case l.Name != "":
			c.Licenses = append(c.Licenses, License{Name: l.Name})
		}
	}
	return c
}

// osPackageTypes are the package URL types of operating system packages,
// which name the distribution they were built for.
var osPackageTypes = map[string]bool{"deb": true, "apk": true, "rpm": true, "alpm": true}

// distroOfPackages returns the operating system that the package URLs of the
// operating system packages among components name, for an SBOM that has no
// operating system component (as the SBOMs Docker attaches to its official
// images, whose packages name it in their os_name and os_version qualifiers).
// Scanners need the operating system to match those packages against its
// advisories: Trivy, for one, ignores them without it. A package URL names it
// with the "distro" qualifier ("ubuntu-24.04", as Syft and Trivy write it), or
// with "os_name" and "os_version" (as Docker Scout does). If the packages name
// several, the one most of them name wins; nil if none, or a tie.
func distroOfPackages(components []Component) *layerscan.Distro {
	type distro struct{ id, version string }
	votes := map[distro]int{}
	for _, c := range components {
		if c.PURL == "" {
			continue
		}
		purl, err := packageurl.FromString(c.PURL)
		if err != nil || !osPackageTypes[strings.ToLower(purl.Type)] {
			continue
		}
		q := purl.Qualifiers.Map()
		id, version := q["os_name"], q["os_version"]
		if id == "" || version == "" {
			id, version = splitDistro(q["distro"])
		}
		if id != "" && version != "" {
			votes[distro{strings.ToLower(id), version}]++
		}
	}
	var best distro
	most, tie := 0, false
	for d, n := range votes {
		switch {
		case n > most:
			best, most, tie = d, n, false
		case n == most:
			tie = true
		}
	}
	if most == 0 || tie {
		return nil
	}
	return &layerscan.Distro{ID: best.id, VersionID: best.version}
}

// splitDistro splits the value of a package URL's "distro" qualifier into the
// distribution's ID and version: "ubuntu-24.04" into "ubuntu" and "24.04",
// "opensuse-leap-15.5" into "opensuse-leap" and "15.5". The version is what
// follows the last "-" that a digit follows.
func splitDistro(value string) (string, string) {
	for i := len(value) - 1; i > 0; i-- {
		if value[i] == '-' && i+1 < len(value) && value[i+1] >= '0' && value[i+1] <= '9' {
			return value[:i], value[i+1:]
		}
	}
	return "", ""
}

// distroOf returns the operating system an SBOM's components describe, if
// any, for the package URLs of scanned packages when no layer scan says.
func distroOf(components []Component) *layerscan.Distro {
	for _, c := range components {
		if c.Type == TypeOperatingSystem && c.Name != "" {
			return &layerscan.Distro{ID: strings.ToLower(c.Name), VersionID: c.Version}
		}
	}
	return nil
}
