package referrers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

const (
	// AnnotationBundlePredicateType is the annotation of a Sigstore bundle
	// referrer that names the predicate type of the in-toto statement it
	// carries. cosign signatures and attestations share their artifact type
	// (the bundle's media type) and only differ in this.
	AnnotationBundlePredicateType = "dev.sigstore.bundle.predicateType"
	// maxRemoveDepth bounds how deep Remove follows referrers of referrers.
	maxRemoveDepth = 16
)

// Kind returns what makes two referrers of one subject the same kind of
// referrer, for Removal.Kinds: their artifact type, refined by the predicate
// type of a Sigstore bundle (so that a signature isn't the same kind as an
// attestation, nor an SPDX attestation the same kind as a CycloneDX one).
func Kind(artifactType string, annotations map[string]string) string {
	if predicateType := annotations[AnnotationBundlePredicateType]; predicateType != "" {
		return artifactType + "; predicateType=" + predicateType
	}
	return artifactType
}

// ManifestKind is Kind of a manifest, as it is listed among the referrers of
// its subject: its artifactType or, without one, its config's media type.
func ManifestKind(artifactType, configMediaType string, annotations map[string]string) string {
	if artifactType == "" {
		artifactType = configMediaType
	}
	return Kind(artifactType, annotations)
}

// Removal says which of the referrers a subject already has Writer.Remove
// removes.
type Removal struct {
	// Keep are the manifests that stay, whatever they are: the ones about to
	// be pushed (again). A kept referrer's own referrers stay too.
	Keep map[v1.Hash]bool
	// Kinds, unless empty, restricts the removal to referrers of these kinds
	// (see Kind). Empty removes referrers of every kind.
	Kinds map[string]bool
}

// removes reports whether r removes a referrer of kind.
func (r Removal) removes(digest v1.Hash, kind string) bool {
	if r.Keep[digest] {
		return false
	}
	return len(r.Kinds) == 0 || r.Kinds[kind]
}

// Remove removes the referrers of subject in repo that removal selects, and
// returns their digests. The registry no longer lists them afterwards: Remove
// deletes their manifests and, on a registry without the referrers API, takes
// them out of the referrers tag of subject. The referrers of a removed referrer
// (such as the signature of a removed SBOM) are removed as well, whatever their
// kind, unless kept: they'd refer to nothing.
//
// Remove isn't meant to run while referrers of the same subject are pushed
// through this Writer: a referrer pushed in between may or may not be removed.
// The referrers tag is edited like Push edits it (conditionally, read back), so
// another writer's concurrent change to the tag isn't lost, but whether a
// referrer it adds is removed is up to the order of the writes. Different
// subjects may be removed from at once.
func (w *Writer) Remove(ctx context.Context, repo name.Repository, subject string, removal Removal) ([]v1.Hash, error) {
	if _, err := v1.NewHash(subject); err != nil {
		return nil, fmt.Errorf("invalid subject digest %q: %w", subject, err)
	}
	client, err := w.deleteClient(ctx, repo)
	if err != nil {
		return nil, err
	}
	var removed []v1.Hash
	visited := map[string]bool{}
	if err := w.remove(ctx, client, repo, subject, removal, 0, visited, &removed); err != nil {
		return removed, err
	}
	return removed, nil
}

// remove is Remove for one subject, depth levels below the subject Remove was
// called for. Removed referrers are appended to removed.
func (w *Writer) remove(ctx context.Context, client *http.Client, repo name.Repository, subject string, removal Removal, depth int, visited map[string]bool, removed *[]v1.Hash) error {
	if visited[subject] {
		return nil
	}
	visited[subject] = true
	if depth > maxRemoveDepth {
		return fmt.Errorf("referrers of %s are nested more than %d levels deep", subject, maxRemoveDepth)
	}

	descriptors, source, err := List(ctx, repo, subject, nil, w.options)
	if err != nil {
		return err
	}
	// removeSubtree removes the referrers of a selected referrer, depth first,
	// so that an interrupted removal doesn't leave referrers of nothing behind.
	removeSubtree := func(digest v1.Hash) error {
		return w.remove(ctx, client, repo, digest.String(), Removal{Keep: removal.Keep}, depth+1, visited, removed)
	}
	if source != SourceTagSchema {
		// The manifests are the listing: deleting one removes it.
		for _, descriptor := range descriptors {
			if !removal.removes(descriptor.Digest, Kind(descriptor.ArtifactType, descriptor.Annotations)) || visited[descriptor.Digest.String()] {
				continue
			}
			if err := removeSubtree(descriptor.Digest); err != nil {
				return err
			}
			if err := w.deleteManifest(ctx, client, repo, descriptor.Digest, source); err != nil {
				return fmt.Errorf("removing the referrer %s of %s: %w", descriptor.Digest, subject, err)
			}
			*removed = append(*removed, descriptor.Digest)
		}
		return nil
	}

	// The tag is maintained by clients: it's the listing, and has to be
	// edited, whether the manifests it lists still exist or not. A referrer's
	// own referrers go before it leaves the tag, and its manifest after (a
	// registry may refuse a tag that lists a manifest it doesn't have): if
	// deleting the manifest fails, it is listed again, so that a retry still
	// finds it.
	entries := map[v1.Hash]tagEntry{}
	for _, descriptor := range descriptors {
		entry, err := w.inspectTagEntry(ctx, repo, subject, descriptor, removal, visited, entries)
		if err != nil {
			return err
		}
		if entry.selected {
			if err := removeSubtree(descriptor.Digest); err != nil {
				return err
			}
		}
	}
	unlinked, unlinkErr := w.removeFromTagSchema(ctx, client, repo, subject, removal, visited, entries)
	// What the tag no longer lists has to go, even if editing it failed in
	// the end: nothing would find it again.
	// Every one is deleted or listed again, whatever happens to the others.
	errs := []error{unlinkErr}
	for _, descriptor := range unlinked {
		err := removeSubtree(descriptor.Digest)
		if err == nil {
			err = w.deleteManifest(ctx, client, repo, descriptor.Digest, source)
		}
		if err != nil {
			if relinkErr := w.relink(ctx, client, repo, subject, descriptor); relinkErr != nil {
				err = errors.Join(err, fmt.Errorf("listing it again: %w", relinkErr))
			}
			errs = append(errs, fmt.Errorf("removing the referrer %s of %s: %w", descriptor.Digest, subject, err))
			continue
		}
		*removed = append(*removed, descriptor.Digest)
	}
	return errors.Join(errs...)
}

// relinkTimeout bounds how long listing a referrer again may take.
const relinkTimeout = time.Minute

// relink lists descriptor in the referrers tag of subject again, after its
// manifest couldn't be deleted. It also does if ctx is done (that may be why
// the deletion failed): what it repairs would be lost otherwise.
func (w *Writer) relink(ctx context.Context, client *http.Client, repo name.Repository, subject string, descriptor v1.Descriptor) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), relinkTimeout)
	defer cancel()
	return w.addToTagSchema(ctx, client, repo, subject, descriptor)
}

// removeFromTagSchema takes the referrers that removal selects out of the
// referrers tag of subject, and returns them. It writes the tag conditionally,
// as addToTagSchema does, and selects again after every failed condition (and
// after a read-back that finds one listed again). What it returns is every
// referrer that a write it made took out of the tag, also when it fails after
// such a write.
func (w *Writer) removeFromTagSchema(ctx context.Context, client *http.Client, repo name.Repository, subject string, removal Removal, visited map[string]bool, entries map[v1.Hash]tagEntry) (unlinkedDescriptors []v1.Descriptor, err error) {
	tag, err := TagSchemaTag(subject)
	if err != nil {
		return nil, err
	}
	unlinked := map[v1.Hash]v1.Descriptor{}
	defer func() {
		for _, descriptor := range unlinked {
			unlinkedDescriptors = append(unlinkedDescriptors, descriptor)
		}
		slices.SortFunc(unlinkedDescriptors, func(a, b v1.Descriptor) int { return strings.Compare(a.Digest.String(), b.Digest.String()) })
	}()
	var conditions conditions
	delay := tagSchemaBaseDelay
	for attempt := 0; ; attempt++ {
		index, version, err := w.getTagIndex(ctx, client, repo, tag)
		if err != nil {
			return nil, err
		}
		var selected []v1.Hash
		var selectedDescriptors []v1.Descriptor
		var kept []v1.Descriptor
		for _, descriptor := range index.Manifests {
			entry, err := w.inspectTagEntry(ctx, repo, subject, descriptor, removal, visited, entries)
			if err != nil {
				return nil, err
			}
			if entry.selected {
				selected = append(selected, descriptor.Digest)
				selectedDescriptors = append(selectedDescriptors, descriptor)
			} else {
				kept = append(kept, descriptor)
			}
		}
		if len(selected) == 0 {
			return nil, nil
		}
		for _, digest := range selected {
			// Listed (again): it's not unlinked until a write takes it out.
			delete(unlinked, digest)
		}
		if attempt == maxTagSchemaAttempts {
			return nil, fmt.Errorf("the referrers tag %s still lists referrers to remove after %d attempts", tag, attempt)
		}

		condition := conditions.next(version)
		// An empty index rather than no tag: deleting a tag can't be made
		// conditional, and "a 404" and an empty index mean the same.
		index.Manifests = kept
		if index.Manifests == nil {
			index.Manifests = []v1.Descriptor{}
		}
		written, err := w.putTagIndex(ctx, client, repo, tag, index, condition)
		if err != nil {
			return nil, err
		}
		if written {
			for _, descriptor := range selectedDescriptors {
				unlinked[descriptor.Digest] = descriptor
			}
			// Read it back: another writer may have replaced it, with or
			// without the entries removed here.
			if err := w.confirmRemoved(ctx, client, repo, tag, selected); err == nil {
				return nil, nil
			} else if !errors.Is(err, errStillListed) {
				return nil, err
			}
			continue
		}
		conditions.rejected(condition)
		if err := sleep(ctx, delay); err != nil {
			return nil, err
		}
		delay *= 2
	}
}

var errStillListed = errors.New("still listed")

// confirmRemoved reads the referrers tag back and reports errStillListed if it
// lists any of digests.
func (w *Writer) confirmRemoved(ctx context.Context, client *http.Client, repo name.Repository, tag string, digests []v1.Hash) error {
	index, _, err := w.getTagIndex(ctx, client, repo, tag)
	if err != nil {
		return err
	}
	for _, descriptor := range index.Manifests {
		if slices.Contains(digests, descriptor.Digest) {
			return errStillListed
		}
	}
	return nil
}

// tagEntry is what inspectTagEntry found out about a manifest that a
// referrers tag lists.
type tagEntry struct {
	// selected says whether the removal removes it.
	selected bool
}

// inspectTagEntry decides whether the removal removes a manifest that the
// referrers tag of subject lists. The descriptors of a tag are written by
// clients, so they are only trusted as far as the manifests confirm them: a
// listed manifest is fetched, and stays (in the tag and the registry) unless it
// refers to subject; its kind is what the manifest says, not the descriptor
// (cosign, for one, records the config's media type in place of the artifact
// type). A listed manifest that no longer exists has the kind its descriptor
// says. The subject itself, or a manifest it (indirectly) refers to, is never
// selected. Entries are remembered in cache across attempts.
func (w *Writer) inspectTagEntry(ctx context.Context, repo name.Repository, subject string, descriptor v1.Descriptor, removal Removal, visited map[string]bool, cache map[v1.Hash]tagEntry) (tagEntry, error) {
	if entry, ok := cache[descriptor.Digest]; ok {
		return entry, nil
	}
	if removal.Keep[descriptor.Digest] || visited[descriptor.Digest.String()] {
		cache[descriptor.Digest] = tagEntry{}
		return tagEntry{}, nil
	}
	artifactType, referred, annotations, err := inspectManifest(ctx, repo, descriptor.Digest.String(), w.options)
	var terr *transport.Error
	var entry tagEntry
	switch {
	case errors.As(err, &terr) && terr.StatusCode == http.StatusNotFound:
		entry.selected = removal.removes(descriptor.Digest, Kind(descriptor.ArtifactType, descriptor.Annotations))
	case err != nil:
		return tagEntry{}, fmt.Errorf("inspecting the referrer %s: %w", descriptor.Digest, err)
	case referred != subject:
		// Not a referrer of subject: the tag lists it by mistake, or isn't a
		// referrers tag at all. Not this removal's to delete.
	default:
		entry.selected = removal.removes(descriptor.Digest, Kind(artifactType, annotations))
	}
	cache[descriptor.Digest] = entry
	return entry, nil
}

// deleteManifest deletes the manifest of a removed referrer. One that is gone
// already is fine. On a registry without the referrers API, the referrers tag
// no longer lists it, so a registry that refuses to delete manifests leaves it
// unreferenced but doesn't stop the removal; with the API, the manifest is the
// listing, so it has to go.
func (w *Writer) deleteManifest(ctx context.Context, client *http.Client, repo name.Repository, digest v1.Hash, source Source) error {
	resp, err := w.do(ctx, client, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodDelete, manifestURL(repo, digest.String()), nil)
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	err = transport.CheckError(resp, http.StatusOK, http.StatusAccepted, http.StatusNoContent)
	if err != nil && source == SourceTagSchema && deleteUnsupported(err) {
		return nil
	}
	return err
}

// deleteUnsupported reports whether err says the registry doesn't delete
// manifests at all (rather than that this one may not be deleted).
func deleteUnsupported(err error) bool {
	var terr *transport.Error
	if !errors.As(err, &terr) {
		return false
	}
	if terr.StatusCode == http.StatusMethodNotAllowed {
		return true
	}
	for _, diagnostic := range terr.Errors {
		if diagnostic.Code == transport.UnsupportedErrorCode {
			return true
		}
	}
	return false
}

// deleteClient returns an authenticated client that may delete from repo
// (which includes pushing to it).
func (w *Writer) deleteClient(ctx context.Context, repo name.Repository) (*http.Client, error) {
	key := "delete " + repo.String()
	w.mu.Lock()
	client := w.clients[key]
	w.mu.Unlock()
	if client != nil {
		return client, nil
	}
	client, err := authenticatedClient(ctx, repo, w.options, repo.Scope(transport.DeleteScope))
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	w.clients[key] = client
	w.mu.Unlock()
	return client, nil
}
