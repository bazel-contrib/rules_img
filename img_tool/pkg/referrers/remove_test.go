package referrers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// newKindReferrer returns a referrer of subject whose kind is configMediaType,
// refined by the predicate type annotation if predicateType is set.
func newKindReferrer(t *testing.T, subject v1.Descriptor, configMediaType, predicateType, marker string) v1.Image {
	t.Helper()
	layer := static.NewLayer([]byte(marker), "application/vnd.test.blob")
	image, err := mutate.AppendLayers(mutate.MediaType(empty.Image, types.OCIManifestSchema1), layer)
	if err != nil {
		t.Fatal(err)
	}
	image = mutate.ConfigMediaType(image, types.MediaType(configMediaType))
	annotations := map[string]string{"marker": marker}
	if predicateType != "" {
		annotations[AnnotationBundlePredicateType] = predicateType
	}
	image = mutate.Annotations(image, annotations).(v1.Image)
	return mutate.Subject(image, subject).(v1.Image)
}

func pushReferrer(t *testing.T, w *Writer, repo name.Repository, referrer v1.Image) v1.Descriptor {
	t.Helper()
	descriptor, err := partialDescriptor(referrer)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Push(context.Background(), repo.Digest(descriptor.Digest.String()), referrer); err != nil {
		t.Fatalf("pushing a referrer: %v", err)
	}
	return descriptor
}

// listed returns the sorted digests of the referrers the registry lists for
// subject, however it lists them.
func listed(t *testing.T, handler http.Handler, repo name.Repository, subject v1.Hash) []string {
	t.Helper()
	rt := handlerTransport{handler: handler}
	descriptors, _, err := List(context.Background(), repo, subject.String(), nil, Options{Transport: rt, Remote: []remote.Option{remote.WithTransport(rt)}})
	if err != nil {
		t.Fatalf("listing referrers: %v", err)
	}
	return digests(descriptors)
}

// exists reports whether the registry has the manifest: a 404 says it
// doesn't, any other error fails the test.
func exists(t *testing.T, handler http.Handler, repo name.Repository, digest v1.Hash) bool {
	t.Helper()
	_, err := remote.Head(repo.Digest(digest.String()), remote.WithTransport(handlerTransport{handler: handler}))
	var terr *transport.Error
	switch {
	case err == nil:
		return true
	case errors.As(err, &terr) && terr.StatusCode == http.StatusNotFound:
		return false
	}
	t.Fatalf("checking for %s: %v", digest, err)
	return false
}

func sortedDigests(hashes ...v1.Hash) []string {
	out := []string{}
	for _, h := range hashes {
		out = append(out, h.String())
	}
	slices.Sort(out)
	return out
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// referrerTree is a subject with referrers of three kinds (one of them kept),
// and a referrer of one of them.
type referrerTree struct {
	subject                 v1.Descriptor
	sbom, signature, kept   v1.Descriptor
	attestation             v1.Descriptor // same artifact type as signature, other predicate type
	signatureOfSBOM         v1.Descriptor
	sbomKind, signatureKind string
}

func pushTree(t *testing.T, w *Writer, repo name.Repository) referrerTree {
	t.Helper()
	var tree referrerTree
	tree.subject = pushSubject(t, w, repo)
	tree.sbom = pushReferrer(t, w, repo, newKindReferrer(t, tree.subject, "application/spdx+json", "", "sbom"))
	tree.signature = pushReferrer(t, w, repo, newKindReferrer(t, tree.subject, "application/vnd.dev.sigstore.bundle.v0.3+json", "https://sigstore.dev/cosign/sign/v1", "signature"))
	tree.attestation = pushReferrer(t, w, repo, newKindReferrer(t, tree.subject, "application/vnd.dev.sigstore.bundle.v0.3+json", "https://spdx.dev/Document/v2.3", "attestation"))
	tree.kept = pushReferrer(t, w, repo, newKindReferrer(t, tree.subject, "application/spdx+json", "", "kept"))
	// Of a kind no removal below selects: it goes with the SBOM because it
	// refers to it, not because of its kind.
	tree.signatureOfSBOM = pushReferrer(t, w, repo, newKindReferrer(t, tree.sbom, "application/vnd.dev.sigstore.bundle.v0.3+json", "https://example.com/other-predicate/v1", "signature of sbom"))
	tree.sbomKind = Kind("application/spdx+json", nil)
	tree.signatureKind = Kind("application/vnd.dev.sigstore.bundle.v0.3+json", map[string]string{AnnotationBundlePredicateType: "https://sigstore.dev/cosign/sign/v1"})
	return tree
}

func TestRemove(t *testing.T) {
	for _, api := range []bool{false, true} {
		name := "tag schema"
		if api {
			name = "referrers API"
		}
		t.Run(name, func(t *testing.T) {
			t.Run("all", func(t *testing.T) {
				handler := newConditionalRegistry(api)
				handler.subjectHeader = api
				w := newTestWriter(t, handler)
				repo := testRepo(t)
				tree := pushTree(t, w, repo)

				removed, err := w.Remove(context.Background(), repo, tree.subject.Digest.String(), Removal{Keep: map[v1.Hash]bool{tree.kept.Digest: true}})
				if err != nil {
					t.Fatalf("Remove() = %v", err)
				}
				want := sortedDigests(tree.sbom.Digest, tree.signature.Digest, tree.attestation.Digest, tree.signatureOfSBOM.Digest)
				if got := sortedDigests(removed...); !slices.Equal(got, want) {
					t.Errorf("Remove() removed %v, want %v", got, want)
				}
				if got, want := listed(t, handler, repo, tree.subject.Digest), sortedDigests(tree.kept.Digest); !slices.Equal(orEmpty(got), want) {
					t.Errorf("the registry lists %v, want only the kept referrer %v", got, want)
				}
				if got := listed(t, handler, repo, tree.sbom.Digest); len(got) != 0 {
					t.Errorf("the removed SBOM still has the referrers %v", got)
				}
				for _, d := range []v1.Hash{tree.sbom.Digest, tree.signature.Digest, tree.attestation.Digest, tree.signatureOfSBOM.Digest} {
					if exists(t, handler, repo, d) {
						t.Errorf("the removed referrer %s still exists", d)
					}
				}
				for _, d := range []v1.Hash{tree.subject.Digest, tree.kept.Digest} {
					if !exists(t, handler, repo, d) {
						t.Errorf("%s was deleted", d)
					}
				}
			})

			t.Run("same kind", func(t *testing.T) {
				handler := newConditionalRegistry(api)
				handler.subjectHeader = api
				w := newTestWriter(t, handler)
				repo := testRepo(t)
				tree := pushTree(t, w, repo)

				removed, err := w.Remove(context.Background(), repo, tree.subject.Digest.String(), Removal{
					Keep:  map[v1.Hash]bool{tree.kept.Digest: true},
					Kinds: map[string]bool{tree.sbomKind: true, tree.signatureKind: true},
				})
				if err != nil {
					t.Fatalf("Remove() = %v", err)
				}
				// The signature of the SBOM goes with it, although it's not
				// of a kind to remove: it would refer to nothing.
				want := sortedDigests(tree.sbom.Digest, tree.signature.Digest, tree.signatureOfSBOM.Digest)
				if got := sortedDigests(removed...); !slices.Equal(got, want) {
					t.Errorf("Remove() removed %v, want %v", got, want)
				}
				// The attestation is a Sigstore bundle as the signature is, but
				// of another predicate type.
				if got, want := listed(t, handler, repo, tree.subject.Digest), sortedDigests(tree.kept.Digest, tree.attestation.Digest); !slices.Equal(got, want) {
					t.Errorf("the registry lists %v, want %v", got, want)
				}
			})
		})
	}
}

// A referrers tag written by another client may list a referrer without its
// artifact type: its kind is read from the manifest.
func TestRemoveInspectsUntypedTagEntries(t *testing.T) {
	handler := newConditionalRegistry(false)
	w := newTestWriter(t, handler)
	repo := testRepo(t)
	subject := pushSubject(t, w, repo)
	sbom := pushReferrer(t, w, repo, newKindReferrer(t, subject, "application/spdx+json", "", "sbom"))
	other := pushReferrer(t, w, repo, newKindReferrer(t, subject, "application/vnd.test.other", "", "other"))

	tag, _ := TagSchemaTag(subject.Digest.String())
	stripped := &v1.IndexManifest{SchemaVersion: 2, MediaType: types.OCIImageIndex, Manifests: []v1.Descriptor{
		{MediaType: types.OCIManifestSchema1, Digest: sbom.Digest, Size: sbom.Size},
		{MediaType: types.OCIManifestSchema1, Digest: other.Digest, Size: other.Size},
	}}
	raw, _ := json.Marshal(stripped)
	if err := remote.Put(repo.Tag(tag), rawIndex{raw}, remote.WithTransport(handlerTransport{handler: handler})); err != nil {
		t.Fatal(err)
	}

	removed, err := w.Remove(context.Background(), repo, subject.Digest.String(), Removal{Kinds: map[string]bool{Kind("application/spdx+json", nil): true}})
	if err != nil {
		t.Fatalf("Remove() = %v", err)
	}
	if got, want := sortedDigests(removed...), sortedDigests(sbom.Digest); !slices.Equal(got, want) {
		t.Errorf("Remove() removed %v, want %v", got, want)
	}
	if got, want := digests(tagIndex(t, handler, repo, subject)), sortedDigests(other.Digest); !slices.Equal(got, want) {
		t.Errorf("the referrers tag lists %v, want %v", got, want)
	}
}

// A referrers tag written by another client may list a referrer with the wrong
// artifact type, a manifest that doesn't refer to the subject, or the subject
// itself: Remove goes by what the manifests say, and only deletes referrers of
// the subject.
func TestRemoveVerifiesTagEntries(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kinds map[string]bool
	}{
		{name: "same kind", kinds: map[string]bool{Kind("application/spdx+json", nil): true}},
		{name: "all"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := newConditionalRegistry(false)
			w := newTestWriter(t, handler)
			repo := testRepo(t)
			subject := pushSubject(t, w, repo)
			sbom := pushReferrer(t, w, repo, newKindReferrer(t, subject, "application/spdx+json", "", "sbom"))
			unrelated := pushSubject(t, w, repo)
			if unrelated.Digest == subject.Digest {
				t.Fatal("pushSubject returned the same image twice")
			}

			tag, _ := TagSchemaTag(subject.Digest.String())
			index := &v1.IndexManifest{SchemaVersion: 2, MediaType: types.OCIImageIndex, Manifests: []v1.Descriptor{
				{MediaType: types.OCIManifestSchema1, Digest: sbom.Digest, Size: sbom.Size, ArtifactType: "application/vnd.oci.empty.v1+json"},
				{MediaType: unrelated.MediaType, Digest: unrelated.Digest, Size: unrelated.Size, ArtifactType: "application/spdx+json"},
				{MediaType: subject.MediaType, Digest: subject.Digest, Size: subject.Size, ArtifactType: "application/spdx+json"},
			}}
			raw, _ := json.Marshal(index)
			if err := remote.Put(repo.Tag(tag), rawIndex{raw}, remote.WithTransport(handlerTransport{handler: handler})); err != nil {
				t.Fatal(err)
			}

			removed, err := w.Remove(context.Background(), repo, subject.Digest.String(), Removal{Kinds: tc.kinds})
			if err != nil {
				t.Fatalf("Remove() = %v", err)
			}
			if got, want := sortedDigests(removed...), sortedDigests(sbom.Digest); !slices.Equal(got, want) {
				t.Errorf("Remove() removed %v, want %v", got, want)
			}
			for _, d := range []v1.Hash{subject.Digest, unrelated.Digest} {
				if !exists(t, handler, repo, d) {
					t.Errorf("%s was deleted", d)
				}
			}
			if got, want := digests(tagIndex(t, handler, repo, subject)), sortedDigests(unrelated.Digest, subject.Digest); !slices.Equal(got, want) {
				t.Errorf("the referrers tag lists %v, want %v", got, want)
			}
		})
	}
}

// failListing fails every request for the referrers tag of one subject.
type failListing struct {
	*conditionalRegistry
	tag string
}

func (f *failListing) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.tag != "" && strings.HasSuffix(r.URL.Path, "/manifests/"+f.tag) {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	f.conditionalRegistry.ServeHTTP(w, r)
}

// A removal that fails below a referrer leaves that referrer in its subject's
// referrers tag, so that a retry finds it and finishes the job.
func TestRemoveRetryFindsUnfinishedSubtree(t *testing.T) {
	registry := &failListing{conditionalRegistry: newConditionalRegistry(false)}
	w := newTestWriter(t, registry)
	repo := testRepo(t)
	tree := pushTree(t, w, repo)

	registry.tag, _ = TagSchemaTag(tree.sbom.Digest.String())
	if _, err := w.Remove(context.Background(), repo, tree.subject.Digest.String(), Removal{}); err == nil {
		t.Fatal("Remove() succeeded although the referrers of the SBOM can't be listed")
	}
	if got := listed(t, registry, repo, tree.subject.Digest); !slices.Contains(got, tree.sbom.Digest.String()) {
		t.Fatalf("after the failed removal, the subject lists %v: the SBOM, whose referrers remain, is no longer found", got)
	}

	registry.tag = ""
	if _, err := w.Remove(context.Background(), repo, tree.subject.Digest.String(), Removal{}); err != nil {
		t.Fatalf("retrying Remove() = %v", err)
	}
	for _, d := range []v1.Hash{tree.sbom.Digest, tree.signatureOfSBOM.Digest} {
		if exists(t, registry, repo, d) {
			t.Errorf("%s still exists after the retry", d)
		}
	}
}

// failDelete refuses to delete one manifest.
type failDelete struct {
	*conditionalRegistry
	digest string
}

func (f *failDelete) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/manifests/"+f.digest) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	f.conditionalRegistry.ServeHTTP(w, r)
}

// A referrer whose manifest can't be deleted stays listed, so that a retry
// finds it and deletes it.
func TestRemoveRelistsReferrerItCantDelete(t *testing.T) {
	registry := &failDelete{conditionalRegistry: newConditionalRegistry(false)}
	w := newTestWriter(t, registry)
	repo := testRepo(t)
	subject := pushSubject(t, w, repo)
	sbom := pushReferrer(t, w, repo, newKindReferrer(t, subject, "application/spdx+json", "", "sbom"))
	other := pushReferrer(t, w, repo, newKindReferrer(t, subject, "application/spdx+json", "", "other"))

	registry.digest = sbom.Digest.String()
	if _, err := w.Remove(context.Background(), repo, subject.Digest.String(), Removal{}); err == nil {
		t.Fatal("Remove() succeeded although the SBOM can't be deleted")
	}
	if got := listed(t, registry, repo, subject.Digest); !slices.Contains(got, sbom.Digest.String()) {
		t.Fatalf("after the failed removal, the subject lists %v: a retry wouldn't find the SBOM", got)
	}
	// The other one was removed all the same.
	if exists(t, registry, repo, other.Digest) {
		t.Error("the referrer that could be deleted still exists")
	}
	registry.digest = ""
	if _, err := w.Remove(context.Background(), repo, subject.Digest.String(), Removal{}); err != nil {
		t.Fatalf("retrying Remove() = %v", err)
	}
	if exists(t, registry, repo, sbom.Digest) {
		t.Error("the SBOM still exists after the retry")
	}
}

// rawIndex is an index manifest to remote.Put as it is.
type rawIndex struct{ raw []byte }

func (r rawIndex) RawManifest() ([]byte, error)        { return r.raw, nil }
func (r rawIndex) MediaType() (types.MediaType, error) { return types.OCIImageIndex, nil }

// interleaving runs hook once, right before the first conditional write of a
// referrers tag reaches the registry: as another writer would, between the
// read and the write of a Writer.
type interleaving struct {
	*conditionalRegistry
	once sync.Once
	hook func()
}

func (i *interleaving) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/manifests/sha256-") && (r.Header.Get("If-Match") != "" || r.Header.Get("If-None-Match") != "") {
		i.once.Do(i.hook)
	}
	i.conditionalRegistry.ServeHTTP(w, r)
}

// Another writer adds a referrer to the tag while Remove edits it: Remove's
// write fails its condition, and the retry keeps what the other writer added
// (as long as the removal doesn't select it), so nothing is lost.
func TestRemoveKeepsConcurrentlyAddedReferrer(t *testing.T) {
	registry := newConditionalRegistry(false)
	repo := testRepo(t)
	setup := newTestWriter(t, registry)
	subject := pushSubject(t, setup, repo)
	old := pushReferrer(t, setup, repo, newKindReferrer(t, subject, "application/spdx+json", "", "old"))
	concurrent := newKindReferrer(t, subject, "application/vnd.test.other", "", "concurrent")
	concurrentDescriptor, _ := partialDescriptor(concurrent)

	handler := &interleaving{conditionalRegistry: registry}
	handler.hook = func() {
		other := newTestWriter(t, registry)
		if err := other.Push(context.Background(), repo.Digest(concurrentDescriptor.Digest.String()), concurrent); err != nil {
			t.Errorf("the concurrent push: %v", err)
		}
	}
	w := newTestWriter(t, handler)
	removed, err := w.Remove(context.Background(), repo, subject.Digest.String(), Removal{Kinds: map[string]bool{Kind("application/spdx+json", nil): true}})
	if err != nil {
		t.Fatalf("Remove() = %v", err)
	}
	if registry.rejected == 0 {
		t.Fatal("the concurrent write didn't make Remove's write fail its condition: the test doesn't test what it means to")
	}
	if got, want := sortedDigests(removed...), sortedDigests(old.Digest); !slices.Equal(got, want) {
		t.Errorf("Remove() removed %v, want %v", got, want)
	}
	if got, want := digests(tagIndex(t, registry, repo, subject)), sortedDigests(concurrentDescriptor.Digest); !slices.Equal(got, want) {
		t.Errorf("the referrers tag lists %v, want the concurrently added %v", got, want)
	}
}

func TestRemoveWithoutReferrers(t *testing.T) {
	for _, api := range []bool{false, true} {
		handler := newConditionalRegistry(api)
		w := newTestWriter(t, handler)
		repo := testRepo(t)
		subject := pushSubject(t, w, repo)
		removed, err := w.Remove(context.Background(), repo, subject.Digest.String(), Removal{})
		if err != nil || len(removed) != 0 {
			t.Errorf("api=%v: Remove() = %v, %v, want nothing removed", api, removed, err)
		}
		if handler.tagWrites != 0 {
			t.Errorf("api=%v: Remove() wrote the referrers tag %d times, want none", api, handler.tagWrites)
		}
	}
}
