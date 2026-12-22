package deploy

import (
	"slices"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
)

// deferSignedTags moves the tags of every image that will be signed into
// registry_tag operations, which deploy applies after signing completes. The
// push operation then uploads the manifest by digest only, so consumers
// resolving a tag never see an unsigned image.
//
// When signForce (--sign_force) is true, images without a Sign config are
// treated as signed as well. If no default sign_setting is configured, signing
// is a no-op and their tags are still written afterward.
//
// extraTags are the CLI --tag values applied to every pushed image (but not
// referrers, matching the uploader). If any push is deferred, extraTags are
// merged directly into the push and registry_tag operations here and nil is
// returned so the uploader does not re-apply them to signed pushes; otherwise
// extraTags is returned unchanged.
//
// Newly created registry_tag operations are prepended before existing ones.
// Because the registry_tag step lets the last operation win on duplicate tags,
// a manifest_tags entry that collides with an index tag still points to the
// child manifest, matching unsigned behavior.
//
// The input ops are not modified.
func deferSignedTags(ops deployOperations, extraTags []string, signForce bool) (deployOperations, []string) {
	signed := func(op api.IndexedPushDeployOperation) bool {
		return !op.Referrer && (op.Sign != nil || signForce)
	}
	if !slices.ContainsFunc(ops.pushes, signed) {
		return ops, extraTags
	}

	pushes := slices.Clone(ops.pushes)
	var tagOps []api.IndexedRegistryTagDeployOperation
	for i := range pushes {
		op := &pushes[i]
		if op.Referrer {
			continue
		}
		tags := uniqueTags(op.Tags, extraTags)
		if !signed(*op) {
			op.Tags = tags
			continue
		}
		op.Tags = nil
		if len(tags) == 0 {
			continue
		}
		base := op.BaseCommandOperation
		base.Command = "registry_tag"
		tagOps = append(tagOps, api.IndexedRegistryTagDeployOperation{
			I:        op.I,
			Strategy: op.Strategy,
			RegistryTagDeployOperation: api.RegistryTagDeployOperation{
				BaseCommandOperation: base,
				PushTarget:           api.PushTarget{Registry: op.Registry, Repository: op.Repository, Tags: tags},
			},
		})
	}
	ops.pushes, ops.tags = pushes, append(tagOps, ops.tags...)
	return ops, nil
}

// uniqueTags returns the distinct non-empty tags from both lists in sorted
// order, or nil if there are none.
func uniqueTags(a, b []string) []string {
	tags := slices.DeleteFunc(slices.Concat(a, b), func(tag string) bool { return tag == "" })
	if len(tags) == 0 {
		return nil
	}
	slices.Sort(tags)
	return slices.Compact(tags)
}
