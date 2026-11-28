package bom

import (
	"strconv"
	"strings"

	cdx "github.com/CycloneDX/cyclonedx-go"
	packageurl "github.com/package-url/packageurl-go"
)

// SourcePackage is the source package an operating system package was built
// from: libssl3t64 from openssl, libc6 from glibc. Scanners look advisories of
// Debian and Ubuntu up by the source package (Trivy, for one, falls back to the
// binary package's name, which advisories don't list), so an SBOM that doesn't
// name it misses their vulnerabilities.
type SourcePackage struct {
	Name string
	// Version is the source package's full version (with the epoch, and the
	// Debian revision or RPM release), or "" if it is the binary package's.
	Version string
}

const (
	// trivyNamespace is the CycloneDX property namespace Trivy reads (and
	// writes) package details from that CycloneDX has no field for. It is
	// registered in the CycloneDX property taxonomy.
	trivyNamespace = "aquasecurity:trivy:"
	// spdxSourcePrefix starts an SPDX package's sourceInfo that names its
	// source package, as Trivy writes and reads it: "built package from:
	// <name> <version>".
	spdxSourcePrefix = "built package from: "
)

// sourceOf returns the source package of an operating system package: the one
// a source SBOM named, else the one its package URL names in its "upstream"
// qualifier (as Syft and the layer scans write it). Other packages have none.
// It also returns the package URL type, which is empty for a package without
// a package URL that a source SBOM named the source package of anyway.
func sourceOf(c Component) (SourcePackage, string) {
	if c.PURL == "" {
		return c.Source, ""
	}
	purl, err := packageurl.FromString(c.PURL)
	if err != nil {
		return c.Source, ""
	}
	typ := strings.ToLower(purl.Type)
	if !osPackageTypes[typ] {
		return SourcePackage{}, ""
	}
	if c.Source.Name != "" {
		return c.Source, typ
	}
	q := purl.Qualifiers.Map()
	upstream := q["upstream"]
	if upstream == "" {
		return SourcePackage{}, ""
	}
	switch typ {
	case "rpm":
		// The file name of the source RPM: <name>-<version>-<release>.src.rpm.
		// It has no epoch: the binary package's is the source's.
		name, version, release, ok := splitSourceRPM(upstream)
		if !ok {
			return SourcePackage{}, ""
		}
		version += "-" + release
		if epoch := q["epoch"]; epoch != "" && epoch != "0" {
			version = epoch + ":" + version
		}
		return SourcePackage{Name: name, Version: version}, typ
	default:
		// deb: <source>[@<version>], apk: <origin>.
		name, version, _ := strings.Cut(upstream, "@")
		return SourcePackage{Name: name, Version: version}, typ
	}
}

// splitSourceRPM splits the file name of a source RPM.
func splitSourceRPM(file string) (name, version, release string, ok bool) {
	base, found := strings.CutSuffix(file, ".src.rpm")
	if !found {
		if base, found = strings.CutSuffix(file, ".nosrc.rpm"); !found {
			return "", "", "", false
		}
	}
	i := strings.LastIndex(base, "-")
	if i <= 0 {
		return "", "", "", false
	}
	j := strings.LastIndex(base[:i], "-")
	if j <= 0 {
		return "", "", "", false
	}
	return base[:j], base[j+1 : i], base[i+1:], true
}

// splitPackageVersion splits a Debian or RPM version into its epoch, version
// and revision (or release), as Trivy records a source package's.
func splitPackageVersion(version string) (epoch int, upstream, revision string) {
	if before, after, found := strings.Cut(version, ":"); found {
		if n, err := strconv.Atoi(before); err == nil {
			epoch, version = n, after
		}
	}
	if i := strings.LastIndex(version, "-"); i > 0 {
		return epoch, version[:i], version[i+1:]
	}
	return epoch, version, ""
}

// sourceProperties returns the CycloneDX properties that name a component's
// source package, as Trivy writes them, or nil.
func sourceProperties(c Component) []cdx.Property {
	source, typ := sourceOf(c)
	if source.Name == "" {
		return nil
	}
	properties := []cdx.Property{{Name: trivyNamespace + "SrcName", Value: source.Name}}
	switch {
	case source.Version == "":
		// The binary package's, which Trivy assumes.
	case typ == "apk" || typ == "":
		// Alpine versions have no epoch, and Trivy keeps no release apart.
		// Without a package URL, the version can't be told apart either.
		properties = append(properties, cdx.Property{Name: trivyNamespace + "SrcVersion", Value: source.Version})
	default:
		epoch, version, release := splitPackageVersion(source.Version)
		properties = append(properties, cdx.Property{Name: trivyNamespace + "SrcVersion", Value: version})
		if release != "" {
			properties = append(properties, cdx.Property{Name: trivyNamespace + "SrcRelease", Value: release})
		}
		if epoch != 0 {
			properties = append(properties, cdx.Property{Name: trivyNamespace + "SrcEpoch", Value: strconv.Itoa(epoch)})
		}
	}
	return properties
}

// sourceFromCycloneDX reads the source package Trivy's properties name.
func sourceFromCycloneDX(properties *[]cdx.Property) SourcePackage {
	if properties == nil {
		return SourcePackage{}
	}
	var name, version, release, epoch string
	for _, p := range *properties {
		switch p.Name {
		case trivyNamespace + "SrcName":
			name = p.Value
		case trivyNamespace + "SrcVersion":
			version = p.Value
		case trivyNamespace + "SrcRelease":
			release = p.Value
		case trivyNamespace + "SrcEpoch":
			epoch = p.Value
		}
	}
	if name == "" {
		return SourcePackage{}
	}
	if version != "" && release != "" {
		version += "-" + release
	}
	if version != "" && epoch != "" && epoch != "0" {
		version = epoch + ":" + version
	}
	return SourcePackage{Name: name, Version: version}
}

// spdxSourceInfo returns the sourceInfo of an SPDX package that names its
// source package, or "".
func spdxSourceInfo(c Component) string {
	source, _ := sourceOf(c)
	if source.Name == "" {
		return ""
	}
	if source.Version == "" {
		return spdxSourcePrefix + source.Name
	}
	return spdxSourcePrefix + source.Name + " " + source.Version
}

// sourceFromSPDX reads the source package an SPDX package's sourceInfo names.
func sourceFromSPDX(sourceInfo string) SourcePackage {
	rest, ok := strings.CutPrefix(sourceInfo, spdxSourcePrefix)
	if !ok {
		return SourcePackage{}
	}
	name, version, _ := strings.Cut(strings.TrimSpace(rest), " ")
	return SourcePackage{Name: name, Version: version}
}
