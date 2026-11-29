package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/google/go-containerregistry/pkg/name"
	registryv1 "github.com/google/go-containerregistry/pkg/v1"
	"golang.org/x/sync/errgroup"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/push"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/referrers"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/registryopts"
)

const (
	// sameTypeReferrersAppend keeps the referrers a subject already has next to
	// the ones a deploy pushes: the default.
	sameTypeReferrersAppend = "append"
	// sameTypeReferrersReplace removes the referrers a subject already has of
	// the kinds a deploy pushes for it (see referrers.Kind).
	sameTypeReferrersReplace = "replace"
)

// referrerPolicy says what a deploy does with the referrers that the subjects
// it attaches referrers to (SBOMs, signatures, attestations) already have in the
// registry, which they do if the same manifest was pushed before.
type referrerPolicy struct {
	// clear removes all of them (--clear-referrers).
	clear bool
	// replaceSameType removes those of the kinds pushed for the subject
	// (--same-type-referrers=replace).
	replaceSameType bool
}

func parseReferrerPolicy(clear bool, sameType string) (referrerPolicy, error) {
	switch sameType {
	case "", sameTypeReferrersAppend:
		return referrerPolicy{clear: clear}, nil
	case sameTypeReferrersReplace:
		return referrerPolicy{clear: clear, replaceSameType: true}, nil
	}
	return referrerPolicy{}, fmt.Errorf("invalid --same-type-referrers %q: want %q or %q", sameType, sameTypeReferrersAppend, sameTypeReferrersReplace)
}

// removes reports whether the policy removes any existing referrers.
func (p referrerPolicy) removes() bool {
	return p.clear || p.replaceSameType
}

// referrerTarget is a subject that a deploy attaches referrers to, in one
// repository.
type referrerTarget struct {
	repository string // fully qualified, as name.Repository.Name returns it
	subject    string
}

// referrerPlan is what a deploy will push, as far as the referrers of its
// subjects are concerned. It is complete before anything is pushed, so that
// the referrers to remove are removed before the first one is written: once a
// deploy writes the referrers tag of a subject, removing from it at the same
// time would race with its own writes.
type referrerPlan struct {
	repositories map[string]name.Repository
	// pushed are the manifests pushed to each repository: they stay.
	pushed map[string]map[registryv1.Hash]bool
	// kinds are the kinds of referrers (see referrers.Kind) pushed for each
	// subject.
	kinds map[referrerTarget]map[string]bool
}

func newReferrerPlan() *referrerPlan {
	return &referrerPlan{
		repositories: map[string]name.Repository{},
		pushed:       map[string]map[registryv1.Hash]bool{},
		kinds:        map[referrerTarget]map[string]bool{},
	}
}

func (p *referrerPlan) repository(registry, repository string) (name.Repository, error) {
	repo, err := name.NewRepository(registry+"/"+repository, registryopts.NameOptions()...)
	if err != nil {
		return name.Repository{}, fmt.Errorf("parsing repository %q: %w", registry+"/"+repository, err)
	}
	if _, ok := p.repositories[repo.Name()]; !ok {
		p.repositories[repo.Name()] = repo
		p.pushed[repo.Name()] = map[registryv1.Hash]bool{}
	}
	return repo, nil
}

func (p *referrerPlan) addPushed(repo name.Repository, digest string) error {
	h, err := registryv1.NewHash(digest)
	if err != nil {
		return err
	}
	p.pushed[repo.Name()][h] = true
	return nil
}

// addReferrer records the referrer manifest raw, pushed to repo.
func (p *referrerPlan) addReferrer(repo name.Repository, raw []byte) error {
	var manifest struct {
		ArtifactType string            `json:"artifactType"`
		Annotations  map[string]string `json:"annotations"`
		Config       *struct {
			MediaType string `json:"mediaType"`
		} `json:"config"`
		Subject *struct {
			Digest string `json:"digest"`
		} `json:"subject"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return fmt.Errorf("parsing a referrer: %w", err)
	}
	if manifest.Subject == nil || manifest.Subject.Digest == "" {
		// Not a referrer to the registry either: it is pushed as an image.
		return nil
	}
	configMediaType := ""
	if manifest.Config != nil {
		configMediaType = manifest.Config.MediaType
	}
	target := referrerTarget{repository: repo.Name(), subject: manifest.Subject.Digest}
	if p.kinds[target] == nil {
		p.kinds[target] = map[string]bool{}
	}
	p.kinds[target][referrers.ManifestKind(manifest.ArtifactType, configMediaType, manifest.Annotations)] = true
	return nil
}

// addPushOperations records the manifests that ops push, and the referrers
// among them. vfs serves their manifests.
func (p *referrerPlan) addPushOperations(ops []api.IndexedPushDeployOperation, vfs push.VFS, overrideRegistry, overrideRepository string) error {
	opts := signOptions{overrideRegistry: overrideRegistry, overrideRepository: overrideRepository}
	for _, op := range ops {
		repo, err := p.repository(opRegistry(op, opts), opRepository(op, opts))
		if err != nil {
			return err
		}
		if err := p.addPushed(repo, op.Root.Digest); err != nil {
			return err
		}
		for _, m := range op.Manifests {
			if m.Descriptor.Digest == "" {
				continue
			}
			if err := p.addPushed(repo, m.Descriptor.Digest); err != nil {
				return err
			}
		}
		if !op.Referrer {
			continue
		}
		// A referrer index's children may be referrers too (of the children
		// of the index it refers to), so they're recorded like the root.
		manifests := []string{op.Root.Digest}
		for _, m := range op.Manifests {
			if m.Descriptor.Digest != "" {
				manifests = append(manifests, m.Descriptor.Digest)
			}
		}
		for _, manifest := range manifests {
			if err := p.addReferrerManifest(repo, vfs, manifest); err != nil {
				return err
			}
		}
	}
	return nil
}

// addReferrerManifest records the manifest digest that vfs serves, pushed to
// repo, if it is a referrer.
func (p *referrerPlan) addReferrerManifest(repo name.Repository, vfs push.VFS, manifest string) error {
	digest, err := registryv1.NewHash(manifest)
	if err != nil {
		return err
	}
	taggable, err := vfs.Taggable(digest)
	if err != nil {
		return fmt.Errorf("reading the referrer %s: %w", manifest, err)
	}
	raw, err := taggable.RawManifest()
	if err != nil {
		return fmt.Errorf("reading the referrer %s: %w", manifest, err)
	}
	if err := p.addReferrer(repo, raw); err != nil {
		return fmt.Errorf("the referrer %s: %w", manifest, err)
	}
	return nil
}

// addSignatures records the signatures (and attestations) that will be pushed.
func (p *referrerPlan) addSignatures(signed []signedArtifacts) error {
	for _, s := range signed {
		repo, err := p.repository(s.registry, s.repository)
		if err != nil {
			return err
		}
		for _, img := range s.imgs {
			digest, err := img.Digest()
			if err != nil {
				return fmt.Errorf("computing signature digest: %w", err)
			}
			raw, err := img.RawManifest()
			if err != nil {
				return fmt.Errorf("reading signature %s: %w", digest, err)
			}
			p.pushed[repo.Name()][digest] = true
			if err := p.addReferrer(repo, raw); err != nil {
				return fmt.Errorf("signature %s: %w", digest, err)
			}
		}
	}
	return nil
}

// removeExisting removes the referrers that the planned subjects already have,
// as policy says, up to jobs subjects at once, and reports them on log. It
// must return before any referrer is pushed.
//
// Subjects are independent of each other: each has its own referrers tag (or
// listing), and Writer.Remove only follows referrers it removes, which belong
// to exactly one subject and are never planned (a planned manifest is kept). So
// no two subjects edit the same tag.
func (p *referrerPlan) removeExisting(ctx context.Context, writer *referrers.Writer, policy referrerPolicy, jobs int, log io.Writer) error {
	if !policy.removes() || len(p.kinds) == 0 {
		return nil
	}
	targets := make([]referrerTarget, 0, len(p.kinds))
	for target := range p.kinds {
		targets = append(targets, target)
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].repository != targets[j].repository {
			return targets[i].repository < targets[j].repository
		}
		return targets[i].subject < targets[j].subject
	})

	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	if jobs > 0 {
		g.SetLimit(jobs)
	}
	for _, target := range targets {
		repo := p.repositories[target.repository]
		removal := referrers.Removal{Keep: p.pushed[target.repository]}
		if !policy.clear {
			removal.Kinds = p.kinds[target]
		}
		g.Go(func() error {
			removed, err := writer.Remove(gctx, repo, target.subject, removal)
			if len(removed) > 0 {
				mu.Lock()
				for _, digest := range removed {
					fmt.Fprintf(log, "    removed existing referrer %s@%s of %s\n", repo, digest, target.subject)
				}
				mu.Unlock()
			}
			if err != nil {
				return fmt.Errorf("removing the existing referrers of %s@%s: %w", repo, target.subject, err)
			}
			return nil
		})
	}
	return g.Wait()
}

// errWorkerReferrerFlags rejects the flags that remove existing referrers in
// the persistent worker. Its work requests run at once, and may push referrers
// of the same subjects: removing for one would have to know which of them the
// others push, and finish before they write any.
var errWorkerReferrerFlags = errors.New("--clear-referrers and --same-type-referrers are not supported by the persistent worker; run img deploy without --persistent_worker")

// rejectWorkerReferrerFlags returns errWorkerReferrerFlags if args, the
// arguments the persistent worker was started with, set one of those flags.
func rejectWorkerReferrerFlags(args []string) error {
	for _, arg := range args {
		key, _, _ := strings.Cut(arg, "=")
		if key == "--clear-referrers" || key == "--same-type-referrers" {
			return errWorkerReferrerFlags
		}
	}
	return nil
}
