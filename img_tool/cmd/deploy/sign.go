package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/bazelbuild/rules_go/go/runfiles"
	"github.com/google/go-containerregistry/pkg/name"
	registryv1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/ocilayout"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/referrers"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/registryopts"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/signer"
)

// signOptions carries the runtime signing configuration derived from the CLI.
type signOptions struct {
	settingFiles       []string
	defaultSetting     string
	force              bool
	targetOverride     []string
	overrideRegistry   string
	overrideRepository string

	// pushTransport and jobs configure the pusher created for registry-path
	// signing (applySignOperations). They are unused by the --sink path, which
	// captures signatures locally instead of pushing.
	pushTransport http.RoundTripper
	jobs          int

	// artifacts serves the referrers that are pushed, so their SBOMs can be
	// attested (the sbom_attestations target).
	artifacts artifactSource
}

// attester makes attestations, as signer.Subprocess does.
type attester interface {
	AttestArtifacts(ctx context.Context, subject registryv1.Descriptor, predicateType string, predicate json.RawMessage) ([]registryv1.Image, error)
}

// provenanceMaker makes SLSA provenance, as signer.Subprocess does.
type provenanceMaker interface {
	ProvenanceArtifacts(ctx context.Context, request signer.ProvenanceRequest) ([]registryv1.Image, error)
}

// artifactSource serves the images of a deploy, as deployvfs.VFS does.
type artifactSource interface {
	Image(digest registryv1.Hash) (registryv1.Image, error)
}

// signDecision is the outcome of deciding whether and how a push operation is
// signed.
type signDecision struct {
	sign       bool
	bestEffort bool
	setting    *api.Descriptor // explicit op setting, or nil to use the default
	// targets are the effective targets: roots/child_manifests/provenance of an
	// image, or referrers/sbom_attestations of a referrer.
	targets map[string]bool
}

// signEmitter attaches the signature artifacts produced for one subject of a
// push operation to their destination (a registry repository or a local sink).
// It is the only part of the signing flow that differs between the registry
// push and --sink paths.
type signEmitter func(ctx context.Context, op api.IndexedPushDeployOperation, subject api.Descriptor, imgs []registryv1.Image) error

// signedArtifacts are the signature artifacts (or attestations) a signer
// plugin produced for one subject, and the repository they are pushed to.
type signedArtifacts struct {
	registry, repository string
	subject              api.Descriptor
	imgs                 []registryv1.Image
	// bestEffort says that failing to push them is a warning, not an error,
	// as failing to sign them would have been.
	bestEffort bool
}

// applySignOperations signs the eligible push operations after they have been
// pushed to the registry. Referrers are attached to each signed subject.
// Signing runs sequentially so interactive signer prompts (touch/PIN/OIDC) do
// not interleave.
func applySignOperations(ctx context.Context, pushOps []api.IndexedPushDeployOperation, settings api.DeploySettings, opts signOptions) error {
	signed, err := signForRegistry(ctx, pushOps, settings, opts)
	if err != nil || len(signed) == 0 {
		return err
	}
	writer, err := newReferrerWriter(opts.pushTransport, opts.jobs)
	if err != nil {
		return err
	}
	return pushSignatures(ctx, writer, signed)
}

// newReferrerWriter returns a Writer for pushing (and removing) referrers.
//
// It creates its own pusher: the deploy push path uses an internally-created
// pusher in PushAll, and the top-level pusher is scoped to registry_tag
// operations, so neither is available here.
func newReferrerWriter(transport http.RoundTripper, jobs int) (*referrers.Writer, error) {
	pusher, err := remote.NewPusher(registryopts.Default().WithTransport(transport).WithJobs(jobs).Remote()...)
	if err != nil {
		return nil, fmt.Errorf("creating pusher for referrers: %w", err)
	}
	return referrers.NewWriter(pusher, registryopts.Referrers(transport)).WithJobs(jobs), nil
}

// signForRegistry signs the eligible push operations, for pushing the
// signatures to the registry (with pushSignatures). It needs nothing from the
// registry, so it may run before the subjects are pushed.
func signForRegistry(ctx context.Context, pushOps []api.IndexedPushDeployOperation, settings api.DeploySettings, opts signOptions) ([]signedArtifacts, error) {
	store, rfHandle, err := signStore(opts)
	if err != nil {
		return nil, err
	}
	if !anyOpSigns(pushOps, store, opts) {
		return nil, nil
	}

	// Referrers are attached to their subject in the registry, so a pusher is
	// required. The bes strategy has no deploy-time pusher (the build-event
	// syncer owns the push), so signing is unsupported there and is reported
	// per operation (honoring best-effort) by the precheck below.
	precheck := func(op api.IndexedPushDeployOperation) error {
		if settings.PushStrategy != "bes" {
			return nil
		}
		reg, repo := opRegistry(op, opts), opRepository(op, opts)
		return fmt.Errorf("cannot sign %s/%s@%s: deploy-time signing is unsupported for push strategy %q", reg, repo, op.Root.Digest, settings.PushStrategy)
	}
	var signed []signedArtifacts
	override := normalizeTargets(opts.targetOverride)
	emit := func(ctx context.Context, op api.IndexedPushDeployOperation, subject api.Descriptor, imgs []registryv1.Image) error {
		signed = append(signed, signedArtifacts{
			registry:   opRegistry(op, opts),
			repository: opRepository(op, opts),
			subject:    subject,
			imgs:       imgs,
			bestEffort: decideSigning(op, store, opts.force, override).bestEffort,
		})
		return nil
	}
	if err := forEachSignature(ctx, pushOps, settings, store, rfHandle, opts, precheck, emit); err != nil {
		return nil, err
	}
	return signed, nil
}

// pushSignatures pushes what signForRegistry signed, attached to its subjects,
// which must have been pushed already. Failing to push the signatures of a
// best-effort operation is a warning, as failing to sign it is.
func pushSignatures(ctx context.Context, writer *referrers.Writer, signed []signedArtifacts) error {
	for _, s := range signed {
		repository, err := name.NewRepository(s.registry+"/"+s.repository, registryopts.NameOptions()...)
		if err != nil {
			return fmt.Errorf("parsing repository %q: %w", s.registry+"/"+s.repository, err)
		}
		pushed, err := signer.PushReferrers(ctx, writer, repository, s.imgs)
		if err != nil && s.bestEffort {
			fmt.Fprintf(os.Stderr, "warning: pushing the signatures of %s/%s@%s skipped: %v\n", s.registry, s.repository, s.subject.Digest, err)
			continue
		}
		if err != nil {
			return fmt.Errorf("pushing the signatures of %s/%s@%s: %w", s.registry, s.repository, s.subject.Digest, err)
		}
		for _, p := range pushed {
			fmt.Fprintf(os.Stderr, "    signed %s/%s@%s -> %s\n", s.registry, s.repository, s.subject.Digest, p)
		}
	}
	return nil
}

// signIntoSink signs the eligible push operations and captures the resulting
// signature artifacts into the sink s as digest-only referrer manifests of
// their subjects. It is the --sink counterpart of applySignOperations: the
// signature manifests carry the OCI 1.1 `subject` field, so they land in the
// same layout/repository as the subject and, for distribution sinks, appear in
// the generated referrers/ listings (which are built from the on-disk manifests
// at Close). It must therefore run before the sink is finalized.
func signIntoSink(ctx context.Context, s sink, pushOps []api.IndexedPushDeployOperation, settings api.DeploySettings, opts signOptions) error {
	store, rfHandle, err := signStore(opts)
	if err != nil {
		return err
	}
	if !anyOpSigns(pushOps, store, opts) {
		return nil
	}
	emit := func(ctx context.Context, op api.IndexedPushDeployOperation, subject api.Descriptor, imgs []registryv1.Image) error {
		reg, repo := opRegistry(op, opts), opRepository(op, opts)
		for _, img := range imgs {
			si, err := signatureSinkImage(img, reg, repo)
			if err != nil {
				return err
			}
			if err := s.AddImage(ctx, si); err != nil {
				return err
			}
			d, err := img.Digest()
			if err != nil {
				return fmt.Errorf("computing signature digest: %w", err)
			}
			fmt.Fprintf(os.Stderr, "    signed %s/%s@%s -> %s (sink)\n", reg, repo, subject.Digest, d)
		}
		return nil
	}
	return forEachSignature(ctx, pushOps, settings, store, rfHandle, opts, nil, emit)
}

// signStore discovers the sign_settings available to this deploy (the runfiles
// sign_settings area plus any --sign_setting_file) and resolves the
// --default_sign_setting override. A runfiles handle is optional (settings may
// come solely from --sign_setting_file), so failing to construct one is not
// fatal.
func signStore(opts signOptions) (*signer.SettingStore, *runfiles.Runfiles, error) {
	var rfHandle *runfiles.Runfiles
	if rf, err := runfiles.New(); err == nil {
		rfHandle = rf
	}
	store, err := signer.Discover(rfHandle, opts.settingFiles, opts.defaultSetting)
	if err != nil {
		return nil, nil, fmt.Errorf("discovering sign settings: %w", err)
	}
	return store, rfHandle, nil
}

// anyOpSigns reports whether at least one push operation would be signed, so
// callers can skip pusher creation / plugin invocation entirely in the common
// case where nothing is signed.
func anyOpSigns(pushOps []api.IndexedPushDeployOperation, store *signer.SettingStore, opts signOptions) bool {
	override := normalizeTargets(opts.targetOverride)
	for _, op := range pushOps {
		if decideSigning(op, store, opts.force, override).sign {
			return true
		}
	}
	return false
}

// forEachSignature signs every eligible push operation and invokes emit once
// per signed subject with the signer plugin's artifact images. It centralizes
// the sign decision, plugin invocation and best-effort error handling shared by
// the registry push and --sink paths. Signing is sequential so interactive
// plugin prompts do not interleave. precheck (optional) runs before the plugin
// is invoked so an operation that cannot be signed is skipped without prompting.
func forEachSignature(ctx context.Context, pushOps []api.IndexedPushDeployOperation, settings api.DeploySettings, store *signer.SettingStore, rfHandle *runfiles.Runfiles, opts signOptions, precheck func(op api.IndexedPushDeployOperation) error, emit signEmitter) error {
	override := normalizeTargets(opts.targetOverride)

	for _, op := range pushOps {
		decision := decideSigning(op, store, opts.force, override)
		if !decision.sign {
			continue
		}
		reg, repo := opRegistry(op, opts), opRepository(op, opts)
		if precheck != nil {
			if err := precheck(op); err != nil {
				if decision.bestEffort {
					fmt.Fprintf(os.Stderr, "warning: %s\n", err)
					continue
				}
				return err
			}
		}
		if err := signOneEmit(ctx, op, decision, store, settings.DefaultSignSetting, rfHandle, opts.artifacts, emit); err != nil {
			if decision.bestEffort {
				fmt.Fprintf(os.Stderr, "warning: signing %s/%s@%s skipped: %v\n", reg, repo, op.Root.Digest, err)
				continue
			}
			return fmt.Errorf("signing %s/%s@%s: %w", reg, repo, op.Root.Digest, err)
		}
	}
	return nil
}

// signOneEmit signs every selected subject of op (or, for a referrer, attests
// its SBOMs) and hands the resulting artifacts to emit.
func signOneEmit(ctx context.Context, op api.IndexedPushDeployOperation, decision signDecision, store *signer.SettingStore, manifestDefault *api.Descriptor, rf *runfiles.Runfiles, artifacts artifactSource, emit signEmitter) error {
	cfg, err := store.Resolve(decision.setting, manifestDefault)
	if err != nil {
		return err
	}
	sub, err := signer.NewSubprocess(cfg, rf)
	if err != nil {
		return err
	}

	for _, subjectDesc := range collectSubjects(op, decision.targets) {
		vDesc, err := signer.SubjectDescriptor(subjectDesc)
		if err != nil {
			return err
		}
		imgs, err := sub.SignArtifacts(ctx, vDesc)
		if err != nil {
			return fmt.Errorf("signing subject %s: %w", subjectDesc.Digest, err)
		}
		if err := emit(ctx, op, subjectDesc, imgs); err != nil {
			return err
		}
		if !op.Referrer && decision.targets[api.SignTargetProvenance] {
			if err := attestProvenance(ctx, op, subjectDesc, sub, emit); err != nil {
				return err
			}
		}
	}
	if op.Referrer && decision.targets[api.SignTargetSBOMAttestations] {
		return attestSBOMs(ctx, op, sub, artifacts, emit)
	}
	return nil
}

// attestProvenance has the plugin generate and sign SLSA provenance about
// subject, a signed subject of op. The plugin makes the predicate from its
// signing identity; all img adds is what only the build knows: the base image
// the root was built on, as recorded by its pull. It runs at deploy time, so
// nothing about the CI run reaches a build action.
func attestProvenance(ctx context.Context, op api.IndexedPushDeployOperation, subject api.Descriptor, sub provenanceMaker, emit signEmitter) error {
	vDesc, err := signer.SubjectDescriptor(subject)
	if err != nil {
		return err
	}
	request := signer.ProvenanceRequest{Subject: vDesc}
	if subject.Digest == op.Root.Digest {
		base, ok, err := signer.BaseImageDependency(op.OriginalBaseImageRegistries, op.OriginalBaseImageRepository, op.OriginalBaseImageDigest)
		if err != nil {
			return err
		}
		if ok {
			request.BuildDependencies = append(request.BuildDependencies, base)
		}
	}
	imgs, err := sub.ProvenanceArtifacts(ctx, request)
	if err != nil {
		return fmt.Errorf("attesting the SLSA provenance of %s: %w", subject.Digest, err)
	}
	if err := checkRefersTo(imgs, vDesc.Digest, "provenance"); err != nil {
		return err
	}
	return emit(ctx, op, subject, imgs)
}

// checkRefersTo makes sure that every artifact the plugin made is a referrer of
// subject.
func checkRefersTo(imgs []registryv1.Image, subject registryv1.Hash, what string) error {
	for _, img := range imgs {
		manifest, err := img.Manifest()
		if err != nil {
			return fmt.Errorf("reading the signer plugin's %s: %w", what, err)
		}
		if manifest.Subject == nil || manifest.Subject.Digest != subject {
			return fmt.Errorf("the signer plugin's %s doesn't refer to %s", what, subject)
		}
	}
	return nil
}

// attestSBOMs has the plugin attest the SBOMs that the referrer op carries,
// each about the image the referrer refers to (its subject). A referrer that
// carries no SBOM (such as an index, whose children are what carry layers)
// isn't attested.
func attestSBOMs(ctx context.Context, op api.IndexedPushDeployOperation, sub attester, artifacts artifactSource, emit signEmitter) error {
	if op.RootKind == "index" {
		return nil
	}
	if artifacts == nil {
		return fmt.Errorf("attesting the SBOMs of %s: the referrer's contents are unavailable", op.Root.Digest)
	}
	digest, err := registryv1.NewHash(op.Root.Digest)
	if err != nil {
		return err
	}
	referrer, err := artifacts.Image(digest)
	if err != nil {
		return fmt.Errorf("reading the referrer %s: %w", op.Root.Digest, err)
	}
	manifest, err := referrer.Manifest()
	if err != nil {
		return fmt.Errorf("reading the referrer %s: %w", op.Root.Digest, err)
	}
	if manifest.Subject == nil {
		return fmt.Errorf("the referrer %s has no subject", op.Root.Digest)
	}
	subject := *manifest.Subject
	layers, err := referrer.Layers()
	if err != nil {
		return fmt.Errorf("reading the referrer %s: %w", op.Root.Digest, err)
	}
	for i, layer := range layers {
		descriptor := manifest.Layers[i]
		// Only read the blobs that can be SBOMs: the others may be large, or
		// not even available locally.
		if !signer.MaybeSBOM(string(descriptor.MediaType)) || descriptor.Size > signer.MaxSBOMPredicateSize {
			continue
		}
		data, err := readBlob(layer, descriptor.Size)
		if err != nil {
			return fmt.Errorf("reading the blob %s of the referrer %s: %w", descriptor.Digest, op.Root.Digest, err)
		}
		predicateType, ok, err := signer.SBOMPredicateType(string(descriptor.MediaType), data)
		if err != nil {
			return fmt.Errorf("the referrer %s: %w", op.Root.Digest, err)
		}
		if !ok {
			continue
		}
		imgs, err := sub.AttestArtifacts(ctx, registryv1.Descriptor{MediaType: subject.MediaType, Digest: subject.Digest, Size: subject.Size}, predicateType, data)
		if err != nil {
			return fmt.Errorf("attesting the SBOM %s about %s: %w", descriptor.Digest, subject.Digest, err)
		}
		if err := checkRefersTo(imgs, subject.Digest, "attestation of the SBOM "+descriptor.Digest.String()); err != nil {
			return err
		}
		if err := emit(ctx, op, api.Descriptor{MediaType: string(subject.MediaType), Digest: subject.Digest.String(), Size: subject.Size}, imgs); err != nil {
			return err
		}
	}
	return nil
}

func readBlob(layer registryv1.Layer, size int64) ([]byte, error) {
	// The bytes are read here, not uploaded: a layer the deploy may not
	// upload (forbid_layer_push) can still be read where the deploy has it.
	if mountable, ok := layer.(*remote.MountableLayer); ok {
		layer = mountable.Layer
	}
	open := layer.Compressed
	if local, ok := layer.(interface {
		LocalCompressed() (io.ReadCloser, error)
	}); ok {
		open = local.LocalCompressed
	}
	rc, err := open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, signer.MaxSBOMPredicateSize+1))
	if err != nil {
		return nil, err
	}
	// The read stops at the limit, before the digest is verified: a blob
	// larger than its descriptor says must be caught here.
	if int64(len(data)) != size {
		return nil, fmt.Errorf("the blob doesn't have the %d bytes its descriptor says", size)
	}
	return data, nil
}

// signatureSinkImage converts a signature artifact image (produced by a signer
// plugin) into a sinkImage. The signature is a self-contained OCI image
// manifest carrying a `subject` field; its blobs are held in memory (signature
// artifacts are tiny). It is captured with no tags (Refs empty) and the
// subject's registry/repository, so distribution sinks place it under the
// subject's repository and pick it up in the referrers listing.
func signatureSinkImage(img registryv1.Image, registry, repository string) (sinkImage, error) {
	raw, err := img.RawManifest()
	if err != nil {
		return sinkImage{}, fmt.Errorf("reading signature manifest: %w", err)
	}
	manifest, err := img.Manifest()
	if err != nil {
		return sinkImage{}, fmt.Errorf("parsing signature manifest: %w", err)
	}
	mediaType, err := img.MediaType()
	if err != nil {
		return sinkImage{}, fmt.Errorf("reading signature media type: %w", err)
	}

	mem := ocilayout.NewMemBlobSource()
	config, err := img.RawConfigFile()
	if err != nil {
		return sinkImage{}, fmt.Errorf("reading signature config: %w", err)
	}
	mem.Add(manifest.Config.Digest.Hex, config)
	layers, err := img.Layers()
	if err != nil {
		return sinkImage{}, fmt.Errorf("reading signature layers: %w", err)
	}
	for _, l := range layers {
		ld, err := l.Digest()
		if err != nil {
			return sinkImage{}, fmt.Errorf("computing signature layer digest: %w", err)
		}
		rc, err := l.Compressed()
		if err != nil {
			return sinkImage{}, fmt.Errorf("opening signature layer %s: %w", ld, err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return sinkImage{}, fmt.Errorf("reading signature layer %s: %w", ld, err)
		}
		mem.Add(ld.Hex, data)
	}

	child := ocilayout.ManifestInputFromVFS(mem, manifest, raw, nil)
	return sinkImage{
		Registry:   registry,
		Repository: repository,
		Root: resolvedRoot{
			RootData:     raw,
			MediaType:    mediaType,
			ArtifactType: manifest.ArtifactType,
			IsIndex:      false,
			Children:     []ocilayout.ManifestInput{child},
		},
	}, nil
}

// decideSigning determines whether op should be signed and with which effective
// targets (which select SLSA provenance, too: it is made for signed subjects
// only). Precedence: an operation with an explicit Sign config is always
// signed; --sign_force signs any op using the default; and a --sign_targets
// override that includes "referrers" (or "sbom_attestations") signs referrer
// ops using the default.
//
// A referrer op is only signed if its targets select something for it to sign:
// the referrer itself ("referrers"), or its SBOMs ("sbom_attestations").
func decideSigning(op api.IndexedPushDeployOperation, store *signer.SettingStore, force bool, override map[string]bool) signDecision {
	choose := chooseTargets
	if op.Referrer {
		choose = chooseReferrerTargets
	}
	var decision signDecision
	switch {
	case op.Sign != nil:
		decision = signDecision{
			sign:       true,
			bestEffort: op.Sign.BestEffort,
			setting:    op.Sign.Setting,
			targets:    choose(op.Sign.Targets, override),
		}
	case force && store.HasDefault():
		decision = signDecision{sign: true, targets: choose(nil, override)}
	case op.Referrer && (override[api.SignTargetReferrers] || override[api.SignTargetSBOMAttestations]) && store.HasDefault():
		decision = signDecision{sign: true, targets: choose(nil, override)}
	default:
		return signDecision{}
	}
	if op.Referrer && !decision.targets[api.SignTargetReferrers] && !decision.targets[api.SignTargetSBOMAttestations] {
		return signDecision{}
	}
	return decision
}

// collectSubjects returns the descriptors of op to sign, honoring the effective
// target selection. Roots are always included (a referrer's only with the
// referrers target); index children are added when the child_manifests target
// is selected. They are also the subjects of the provenance target.
func collectSubjects(op api.IndexedPushDeployOperation, targets map[string]bool) []api.Descriptor {
	if op.Referrer && !targets[api.SignTargetReferrers] {
		return nil
	}
	var subjects []api.Descriptor
	seen := map[string]bool{}
	add := func(d api.Descriptor) {
		if d.Digest == "" || seen[d.Digest] {
			return
		}
		seen[d.Digest] = true
		subjects = append(subjects, d)
	}

	add(op.Root)
	if targets[api.SignTargetChildManifests] && op.RootKind == "index" {
		for _, m := range op.Manifests {
			add(m.Descriptor)
		}
	}
	return subjects
}

// chooseTargets resolves the effective subject-target set for an operation. A
// runtime override wins; otherwise the operation's build-time targets are used;
// otherwise the default is roots only. Roots are always included.
func chooseTargets(opTargets []string, override map[string]bool) map[string]bool {
	if override != nil {
		return override
	}
	if t := normalizeTargets(opTargets); t != nil {
		return t
	}
	return map[string]bool{api.SignTargetRoots: true}
}

// chooseReferrerTargets is chooseTargets for a referrer op, whose default is
// the referrers target: before there were attestations, a referrer op was
// recorded with a sign config but no targets if referrers were to be signed.
func chooseReferrerTargets(opTargets []string, override map[string]bool) map[string]bool {
	if override != nil {
		return override
	}
	if t := normalizeTargets(opTargets); t != nil {
		return t
	}
	return map[string]bool{api.SignTargetReferrers: true}
}

// normalizeTargets converts a raw target list into a set, expanding "all". It
// returns nil for an empty list so callers can distinguish "no override".
func normalizeTargets(list []string) map[string]bool {
	if len(list) == 0 {
		return nil
	}
	m := map[string]bool{}
	for _, t := range list {
		switch t {
		case "all":
			m[api.SignTargetRoots] = true
			m[api.SignTargetChildManifests] = true
			m[api.SignTargetReferrers] = true
		default:
			m[t] = true
		}
	}
	m[api.SignTargetRoots] = true // roots are always signed
	return m
}

func opRegistry(op api.IndexedPushDeployOperation, opts signOptions) string {
	if opts.overrideRegistry != "" {
		return opts.overrideRegistry
	}
	return op.Registry
}

func opRepository(op api.IndexedPushDeployOperation, opts signOptions) string {
	if opts.overrideRepository != "" {
		return opts.overrideRepository
	}
	return op.Repository
}

// splitCommaList splits a comma-separated flag value into trimmed, non-empty
// elements.
func splitCommaList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
