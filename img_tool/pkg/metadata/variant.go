package metadata

import (
	"fmt"
	"slices"

	"github.com/containerd/platforms"
	specv1 "github.com/opencontainers/image-spec/specs-go/v1"
)

// supportsVariant reports whether target can run the base on the same architecture.
func supportsVariant(base, target specv1.Platform) bool {
	if base.Variant == target.Variant {
		return true
	}
	target = platforms.Normalize(target)
	// containerd enumerates all lower integers for amd64 and arm, even for
	// unknown targets. Limit these to the variants defined in //img/constraints.
	switch target.Architecture {
	case "amd64":
		// Normalize represents amd64/v1 as an empty variant.
		if !slices.Contains([]string{"", "v2", "v3", "v4"}, target.Variant) {
			return false
		}
	case "arm":
		if !slices.Contains([]string{"v5", "v6", "v7", "v8"}, target.Variant) {
			return false
		}
	case "arm64":
		// containerd already has a table of known arm64 variants.
	default:
		return false
	}
	return platforms.Only(target).Match(base)
}

// ValidateDescriptorPlatform checks an OCI layout's platform against the
// declaration. A missing variant can be supplied by the caller. The image
// config must still pass ValidateConfigPlatform in either case.
func ValidateDescriptorPlatform(p specv1.Platform, os, arch, variant string) error {
	if p.OS != os {
		return fmt.Errorf("manifest descriptor OS mismatch: has %s, but %s was requested", p.OS, os)
	}
	if p.Architecture != arch {
		return fmt.Errorf("manifest descriptor architecture mismatch: has %s, but %s was requested", p.Architecture, arch)
	}
	if p.Variant != "" && p.Variant != variant {
		return fmt.Errorf("manifest descriptor variant mismatch: has %s, but %s was requested", p.Variant, variant)
	}
	return nil
}

// ValidateConfigPlatform checks that the platform advertised by a Bazel
// provider can run the image described by the config.
func ValidateConfigPlatform(config specv1.Platform, os, arch, variant string) error {
	if config.OS != os {
		return fmt.Errorf("OS mismatch: config has %s, but %s was requested", config.OS, os)
	}
	if config.Architecture != arch {
		return fmt.Errorf("architecture mismatch: config has %s, but %s was requested", config.Architecture, arch)
	}
	target := config
	target.Variant = variant
	if config.Variant != "" && !supportsVariant(config, target) {
		return fmt.Errorf("variant mismatch: %s cannot run config variant %q. Declare the base variant explicitly when importing the OCI layout", platforms.Format(target), config.Variant)
	}
	return nil
}

// MergedVariant chooses the lowest known variant supporting both the base
// and the target. Keep in sync with merged_variant in img/private/platforms/matching.bzl.
func MergedVariant(base specv1.Platform, targetVariant string) string {
	if base.Variant == "" || base.Variant == targetVariant {
		return targetVariant
	}
	if base.Architecture == "arm" && targetVariant == "" {
		targetVariant = "v7"
	}
	if targetVariant == "" {
		return base.Variant
	}

	target := base
	target.Variant = targetVariant
	if supportsVariant(base, target) {
		return targetVariant
	}
	// ARM64 versions are only partially ordered. For example, neither v9
	// nor v8.6 covers the other, but v9.1 supports both. Only try known
	// candidates, and keep the base verbatim if either input is unknown.
	if platforms.Normalize(target).Architecture == "arm64" && !platforms.Only(base).Match(target) {
		candidate := target
		for minor := 1; minor <= 7; minor++ {
			candidate.Variant = fmt.Sprintf("v9.%d", minor)
			matcher := platforms.Only(candidate)
			if matcher.Match(base) && matcher.Match(target) {
				return candidate.Variant
			}
		}
	}
	return base.Variant
}
