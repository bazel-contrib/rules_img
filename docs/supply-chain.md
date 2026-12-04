# Supply Chain Security: SBOMs, Attestations and Signatures

rules_img can give every image it builds a Software Bill of Materials (SBOM), push it to the
registry next to the image, and sign it there. This guide shows the whole lifecycle and how to set
it up.

![Supply chain lifecycle: pull, build, push](visuals/supply-chain-light.svg#gh-light-mode-only)
![Supply chain lifecycle: pull, build, push](visuals/supply-chain-dark.svg#gh-dark-mode-only)

1. **Pull.** A base image often publishes its own SBOM: as an OCI referrer, as a cosign
   attestation, or as a BuildKit attestation. rules_img can pull it along with the image. If the
   base image has none, you can attach one from your own source (an SBOM database, say), or scan
   the base image's layers.
2. **Build.** An aspect walks each layer's dependencies and collects their `package_metadata`
   (package URL, license, version), the way
   [`@supply_chain_tools//gather_metadata`](https://github.com/bazel-contrib/supply-chain) does.
   Optionally, every layer is also scanned with [syft](https://github.com/anchore/syft). The
   `rules_img_sbom` toolchain merges all of this with the base image's SBOM into one SBOM per image
   (and one per image index), in CycloneDX and/or SPDX.
3. **Push.** `image_push` and `multi_deploy` push the image together with its SBOMs. A
   `signing_config` signs the image and the SBOMs, and can attest each SBOM (a signed in-toto
   statement about the image), and can attach signed SLSA build provenance. All of these are
   OCI referrers of the image: artifacts whose
   `subject` is the image's digest, which tools like `oras`, `cosign`, Trivy and Kyverno find by
   asking the registry "what refers to this image?".

Nothing of this happens until you register an SBOM toolchain: without one, images are built
exactly as before.

## Set up

### 1. Add the modules

```starlark
# MODULE.bazel
bazel_dep(name = "rules_img", version = "...")
bazel_dep(name = "rules_img_sbom", version = "...")           # SBOMs
bazel_dep(name = "rules_img_signer_cosign", version = "...")  # signatures and attestations

# A CycloneDX SBOM for every image. Or :spdx, or :cyclonedx_and_spdx for both.
register_toolchains("@rules_img_sbom//toolchains:cyclonedx")
```

That's enough to get SBOMs: build any image with `--output_groups=sbom` to see them, and every
push now pushes them too. The released modules ship prebuilt binaries, so they need no Go
toolchain. (Building `rules_img_sbom` from source needs a few Gazelle overrides in your root
module: see its [README](/modules/rules_img_sbom/README.md).)

To choose what goes into the SBOM, register your own toolchain instead: see
[Configure SBOM generation](#configure-sbom-generation).

### 2. Configure signing

```starlark
# BUILD.bazel
load("@rules_img//img:signing.bzl", "signing_config")

signing_config(
    name = "sign",
    tool = "@rules_img_signer_cosign",
    targets = [
        "roots",              # the pushed image or index
        "child_manifests",    # each platform manifest of an index
        "referrers",          # the SBOMs
        "sbom_attestations",  # a signed in-toto attestation of each SBOM
        # "provenance",       # SLSA build provenance (keyless, on GitHub Actions only)
    ],
)
```

Turn signing on for the pushes of a release, for example in `.bazelrc`:

```
build:release --@rules_img//img/settings:sign=enabled
build:release --@rules_img//img/settings:sign_setting=//:sign
```

There are two ways to vouch for an SBOM, and you can use both:

- **`referrers`** signs the SBOM itself. It proves who pushed the SBOM. Policies that check Notary
  signatures on referrers (like Kyverno's) need this.
- **`sbom_attestations`** pushes a signed statement that says "this SBOM describes image
  `sha256:...`". It ties the SBOM to the image, which is what `cosign verify-attestation` and
  attestation-based admission policies check. Only the cosign plugin can attest; with
  `@rules_img_signer_notation`, leave it out.

With keyless signing on GitHub Actions, add **`provenance`** to also push signed
[SLSA build provenance](#build-provenance-and-slsa): a statement of how, where and from which
commit the image was built.

Keys and tokens come from the environment `bazel run` runs in, never from the build. To choose
between cosign and Notation, and to set up keys or keyless signing, see
[image signing](image-signing.md).

### 3. Get an SBOM for your base image

An image's SBOM describes its base image too, if rules_img can find the base image's SBOM. There
are three ways, which can be combined.

#### The base image publishes an SBOM

Tell `pull` (or `images.pull`) where to find it:

| The base image publishes its SBOM as                        | Set on `pull`                                                                 |
| ----------------------------------------------------------- | ----------------------------------------------------------------------------- |
| an OCI referrer (`oras attach`, ...)                        | `referrer_digests = ["sha256:..."]`, or `referrer_artifact_types = ["application/vnd.cyclonedx+json", "application/spdx+json"]` |
| a cosign attestation (`sha256-<digest>.att` tag, e.g. distroless) | `referrer_digests = [...]`, or `referrer_cosign_tags = ["att"]`         |
| a BuildKit attestation (`docker buildx build --sbom=true`)  | `referrer_buildkit_attestations = True`                                       |

```starlark
pull(
    name = "distroless",
    digest = "sha256:1a64f46364620465ef9e9a8f5413757dfdf22695e050bbfd7303eeaf17a59383",
    registry = "gcr.io",
    repository = "distroless/static-debian13",
    referrer_digests = [
        "sha256:979aa44e15dd651f8be4efdf83319ea47e62914abff8f9f4397db26538c052d7",  # SBOM of the index
        "sha256:f8945d22e9a7ba70fc282127de007a369df107f8bad8915bdebab344a3075251",  # SBOM of linux/amd64
    ],
)
```

Prefer pinning digests (`referrer_digests`): the pull stays reproducible and takes part in the
repository contents cache. To find the digests, let rules_img look them up and pin them for you:

```shell
bazel run @rules_img//img/pull:referrers                # show what each image's registry has
bazel run @rules_img//img/pull:referrers -- --mode=apply  # add them to referrer_digests
```

`referrer_artifact_types` and `referrer_cosign_tags` instead ask the registry on every fetch (the
`images` extension records what it found in `MODULE.bazel.lock`). `referrer_buildkit_attestations`
stays reproducible, since the index lists the attestations. The attestation manifests themselves
are not searched for referrers or cosign tags: they are attestations, not images. See
[maintaining pulled images](maintaining-pulled-images.md) for `:referrers` and the other
maintenance commands.

To add referrers to an image that another module pulls, use `images.referrers` in your root
module, with the same attributes:

```starlark
images = use_extension("@rules_img//img:extensions.bzl", "images")

images.referrers(
    manifest = "sha256:...",  # the pulled manifest or index, or one of its platform manifests
    referrer_digests = ["sha256:..."],
)
```

#### Attach SBOMs from your own source

If the SBOM of a base image lives somewhere else, such as in your own SBOM database, write a small
repository rule that downloads it, and a *referrer artifact spec* that names it:

```starlark
# sbom_db.bzl
def _sbom_db_impl(rctx):
    rctx.download(
        url = "https://sbom.example.com/api/sboms/{}".format(rctx.attr.image_digest),
        output = "sbom.spdx.json",
        sha256 = rctx.attr.sha256,
    )
    rctx.file("referrers.json", json.encode({"artifacts": [{
        "artifactType": "application/spdx+json",
        "files": [{"path": "sbom.spdx.json", "mediaType": "application/spdx+json"}],
    }]}))
    rctx.file("BUILD.bazel", 'exports_files(["referrers.json"])')

sbom_db = repository_rule(
    implementation = _sbom_db_impl,
    attrs = {"image_digest": attr.string(), "sha256": attr.string()},
)
```

Then pass the spec as `referrer_artifacts` of `pull`, `images.pull` or `images.referrers`:

```starlark
pull(
    name = "base",
    digest = "sha256:...",
    registry = "registry.example.com",
    repository = "base",
    referrer_artifacts = ["@base_sbom//:referrers.json"],
)
```

Each artifact of the spec becomes an OCI artifact whose subject is the pulled image, and from then
on it is a referrer like any pulled one. The spec's fields:

| Field                             | Required | Meaning                                                                                                             |
| --------------------------------- | -------- | ------------------------------------------------------------------------------------------------------------------- |
| `artifacts[].artifactType`        | yes      | The artifact type, such as `application/spdx+json` or `application/vnd.cyclonedx+json`.                             |
| `artifacts[].subject`             | no       | The digest of the manifest it is about. Defaults to the pulled manifest or index (or `manifest` of `images.referrers`); may be one of its platform manifests. |
| `artifacts[].annotations`         | no       | Annotations of the artifact manifest.                                                                               |
| `artifacts[].files[].path`        | yes      | The file, relative to the spec's directory (it must not leave it).                                                  |
| `artifacts[].files[].mediaType`   | yes      | The file's media type.                                                                                              |
| `artifacts[].files[].annotations` | no       | Annotations of the file's layer. `org.opencontainers.image.title` defaults to the file's name.                      |

#### Scan the base image's layers

If the base image has no SBOM at all, its layers are scanned instead (`"layer_scan"` is one of
the toolchain's default `sources`, see below), as long as the base image is pulled with
`layer_handling = "eager"` (a shallow pull doesn't download the layers, so there is nothing to
scan).

## Describe your own code: `package_metadata`

Your own targets are described by their [`package_metadata`](https://github.com/bazel-contrib/supply-chain):
a package URL (purl), licenses and a version. Rulesets attach it to what they fetch (Gazelle's
`go_deps` does for every Go module, for example); for your own code, add it to the package:

```starlark
load("@package_metadata//rules:package_metadata.bzl", "package_metadata")

package(default_package_metadata = [":package_metadata"])

package_metadata(
    name = "package_metadata",
    purl = "pkg:generic/my-app@1.2.3",
)
```

Every layer's dependencies are walked, so whatever a layer is built from ends up in the SBOM, with
dependencies between packages that follow the build graph. A layer scan adds what package metadata
doesn't know about, such as the Go standard library compiled into a binary, or the packages of a
`.deb` unpacked into a layer.

## Configure SBOM generation

The toolchains in `@rules_img_sbom//toolchains` use the defaults. To change them, declare your own
`sbom_toolchain` and register it instead:

```starlark
# BUILD.bazel
load("@rules_img_sbom//sbom:toolchain.bzl", "sbom_toolchain")

sbom_toolchain(
    name = "sbom_toolchain",
    formats = ["cyclonedx", "spdx"],
    sources = ["base_sbom", "package_metadata"],  # no layer scans
)

toolchain(
    name = "sbom",
    toolchain = ":sbom_toolchain",
    toolchain_type = "@rules_img//img:automatic_referrers_toolchain_type",
)
```

```starlark
# MODULE.bazel
register_toolchains("//:sbom")
```

| Attribute            | Default                                           | What it does                                                                                                                                                                                                       |
| -------------------- | ------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `formats`            | `["cyclonedx"]`                                   | `cyclonedx` (CycloneDX 1.6 JSON) and/or `spdx` (SPDX 2.3 JSON). Each SBOM is a referrer of its own.                                                                                                                |
| `sources`            | `["base_sbom", "package_metadata", "layer_scan"]` | What an SBOM is made from: the base image's SBOM, the `package_metadata` of the layers' dependencies, and/or `layer_scan` (syft). A package found by several sources is one component.                         |
| `base_sbom`          | `inherit`                                         | `inherit` copies the base image's packages into the image's SBOM (scanners like grype read a single document); `reference` only links to the base image's SBOM; `ignore` leaves it out.                           |
| `scan_pulled_layers` | `best_effort`                                     | With `layer_scan`: scan the layers of pulled base images if they were downloaded (`best_effort`), fail if they weren't (`required`), or don't (`disabled`).                                                      |
| `scan_built_layers`  | `enabled`                                         | With `layer_scan`: scan the layers Bazel builds (`enabled`, `disabled`).                                                                                                                                           |
| `index_sbom`         | `aggregate`                                       | An image index's SBOM lists its platform manifests and links to their SBOMs. `aggregate` also copies their packages in, since scanners given a multi-platform tag (like Trivy) read only the index's SBOM; `reference` doesn't. |
| `child_sboms`        | `publish`                                         | `publish` pushes each platform manifest's SBOM along with the index; `drop` pushes only the index's (needs `index_sbom = "aggregate"`).                                                                          |
| `pushed_image_purls` | `enabled`                                         | The SBOMs pushed with an image name it where it is pushed (`pkg:docker/<repository>@<digest>?repository_url=<registry>`), one set per destination. With `disabled`, every push pushes the same SBOMs.          |
| `timestamp`          | `none`                                            | The creation time the SBOMs record: `none`, `stamp` (the workspace status key `stamp_key`, `BUILD_TIMESTAMP` by default, for stamped images), or `now`.                                                          |
| `artifact_types`     | the format's media type                           | The artifact type of the SBOM referrers, per format, such as `{"cyclonedx": "sbom/cyclone-dx"}` for Kyverno's Notary Project examples.                                                                           |

By default, SBOMs are reproducible: an unchanged image gets the same SBOMs, byte for byte, on any
machine, so their referrer digests (and signatures) don't change between builds. Only
`timestamp = "now"` (or `stamp` with a volatile key) breaks that.

### Look at the SBOMs before pushing

```shell
bazel build //app:image --output_groups=sbom         # the image's SBOMs (for an index, its manifests' too)
bazel build //app:push  --output_groups=sbom         # the SBOMs exactly as this push pushes them
bazel build //app:image --output_groups=layer_scans  # what the layer scans found
```

With `pushed_image_purls` enabled (the default), the SBOMs of a push name the image where it is
pushed, so the `sbom` output group of an `image_push`, or of an image with `push_specs`, has those
SBOMs, one set per destination. Otherwise it has the image's own SBOMs. A `multi_deploy` has the
`sbom` output group of each of its operations.

If `sbom` is already the name of an output group of yours (one of an aspect, say), give the
SBOMs another one:

```
common --@rules_img//img/settings:sbom_output_group=image_sboms
```

Any SBOM tool reads them, for example `grype sbom:<path>` to check them for vulnerabilities.

### Turn it off

- For one image: `automatic_referrers = "disabled"` on `image_manifest`, `image_index` or
  `image_from_binary`. Artifacts (an `image_manifest` with `artifact_type`, `subject` or
  `config_media_type`, like a Helm chart) get no SBOM anyway.
- For one push: `push_automatic_referrers = "disabled"` on `image_push` or `image_push_spec`.
- For every push of a build: `--@rules_img//img/settings:push_automatic_referrers=disabled`.

## Push and verify

Push as usual, with signing turned on:

```shell
bazel run //app:push --config=release
```

Every referrer is attached to an image digest, so check them by digest:

```shell
IMAGE=ghcr.io/you/app
DIGEST=$(crane digest $IMAGE:latest)
```

**See what was pushed.** The image, its SBOMs, their signatures and the SBOM attestations, as a
tree of referrers:

```shell
oras discover $IMAGE@$DIGEST
regctl artifact tree $IMAGE@$DIGEST
```

**Download an SBOM:**

```shell
regctl artifact get --subject $IMAGE@$DIGEST \
  --filter-artifact-type application/vnd.cyclonedx+json > sbom.cdx.json
```

**Scan the image through its SBOM**, without pulling its layers:

```shell
trivy image --sbom-sources oci --scanners vuln $IMAGE@$DIGEST
grype sbom:sbom.cdx.json
```

To check what Trivy read from the SBOM (the operating system, and how many packages of each kind it
matched against its advisories), look at its JSON report:

```shell
trivy image --sbom-sources oci --scanners vuln --format json $IMAGE@$DIGEST \
  | jq '.Metadata.OS, [.Results[] | {Target, Type, packages: (.Packages | length), vulnerabilities: (.Vulnerabilities | length)}]'
```

Trivy ignores operating system packages unless the SBOM names the operating system. If it reports
`Detected OS family="none"`, the base image's SBOM didn't name one, and neither did the packages'
URLs. A scan of the base image's layers (`layer_scan`, on by default) reads it from
`/etc/os-release`, but only if they were downloaded: pull the base image with
`layer_handling = "eager"`. A layer scan also records the source package of each operating
system package (`openssl` for `libssl3t64`). Debian and Ubuntu file their advisories under
source packages, so the SBOMs name them the way Trivy's own SBOMs do. Trivy warns about any SBOM it didn't make itself
("Third-party SBOM may lead to inaccurate vulnerability detection").

**Verify the signature** of the image (with a key; for keyless signatures, pass
`--certificate-identity` and `--certificate-oidc-issuer` instead of `--key`):

```shell
cosign verify --new-bundle-format --key cosign.pub $IMAGE@$DIGEST
```

**Verify the SBOM attestation**, and read the SBOM out of it:

```shell
cosign verify-attestation --new-bundle-format --key cosign.pub \
  --type https://cyclonedx.org/bom $IMAGE@$DIGEST \
  | jq -r .payload | base64 -d | jq .predicate
```

For the SPDX SBOM, use its versioned predicate type, `--type https://spdx.dev/Document/v2.3`. If
you signed with a key and `--tlog-upload=false`, add `--insecure-ignore-tlog=true` to both
commands. For Notation signatures, see the
[Notation plugin's README](/modules/rules_img_signer_notation/README.md#verifying).

### Pushing the same image again

An unchanged image has the same digest every time it is pushed, so the registry already lists the
referrers of the last push. By default, a new push adds its referrers next to those. Signatures
differ on every push, so they pile up. Two `img deploy` flags change this. Pass them after `--`:

```shell
# Replace the older referrers of each kind this push attaches (SBOMs, signatures, attestations):
bazel run //app:push --config=release -- --same-type-referrers=replace
# Remove all older referrers of the images this push attaches referrers to:
bazel run //app:push --config=release -- --clear-referrers
```

Both remove the older referrers before anything is pushed, and both keep the referrers that this
push uploads again (a reproducible SBOM has the same digest every time). An image this push attaches
nothing to keeps its referrers. A removed referrer takes its own referrers with it, such as the
signature of a removed SBOM.

A kind is an artifact type. For Sigstore bundles, the predicate type also counts, so a new cosign
signature replaces the older signatures but not the SBOM attestations.

Removing a referrer deletes its manifest, so the credentials need permission to delete. On
registries without the referrers API, the referrer is also taken out of the subject's referrers tag.
The tag is updated conditionally, so a referrer that another push adds at the same time isn't lost.
The persistent worker doesn't support these flags.

## Build provenance and SLSA

### What each artifact proves

The referrers that rules_img pushes answer different questions. A policy should check the one that
answers its question.

| Artifact | Says | Who vouches for its content |
| --- | --- | --- |
| **Signature** (`roots`, `child_manifests`) | "This identity signed this digest." | Only who signed. It says nothing about what is inside the image, or how it was built. |
| **SBOM attestation** (`sbom_attestations`) | "This SBOM describes this digest": what is inside the image. | The build. The SBOM is generated by Bazel rules and tools, and asserted as it is. It has no SLSA level: SLSA's build track rates provenance only. |
| **Provenance** (`provenance`) | How, where and from which source the image was built: the repository, ref and commit, the workflow, its trigger, the runner, the run. | The CI platform. Every field about the build comes from the claims of the OIDC token the CI platform issued, which Fulcio also certifies. |

### Provenance at deploy time

With `"provenance"` among the `targets` of a cosign `signing_config`, `img deploy` asks the plugin
for provenance about each signed manifest (the roots, and with `child_manifests` each platform
manifest), and pushes it as a referrer with predicate type `https://slsa.dev/provenance/v1` and
the annotations `dev.sigstore.bundle.content=dsse-envelope` and
`dev.sigstore.bundle.predicateType=https://slsa.dev/provenance/v1`, as cosign does.

The plugin generates the provenance from the claims of the OIDC token it signs with, exactly as
[`actions/attest-build-provenance`](https://github.com/actions/attest-build-provenance) does:
the same `buildType` (`https://actions.github.io/buildtypes/workflow/v1`), `externalParameters`,
`internalParameters`, source `resolvedDependencies[0]`, `builder.id` and `invocationId`. So the
provenance agrees with the certificate's extensions by construction, `GITHUB_*` environment
variables can't change it, and policies written for `actions/attest-build-provenance` and
`gh attestation verify` keep working. Here is what a push from the `release.yml` workflow of
`octo-org/app` gets:

```json
{
  "buildDefinition": {
    "buildType": "https://actions.github.io/buildtypes/workflow/v1",
    "externalParameters": {
      "workflow": {"ref": "refs/tags/v1.2.3", "repository": "https://github.com/octo-org/app", "path": ".github/workflows/release.yml"}
    },
    "internalParameters": {
      "github": {"event_name": "push", "repository_id": "123456789", "repository_owner_id": "987654", "runner_environment": "github-hosted"}
    },
    "resolvedDependencies": [
      {"uri": "git+https://github.com/octo-org/app@refs/tags/v1.2.3", "digest": {"gitCommit": "8d4c5b0d..."}},
      {
        "uri": "pkg:docker/library/debian@sha256:1a64f463...?repository_url=index.docker.io",
        "digest": {"sha256": "1a64f463..."},
        "name": "base-image",
        "annotations": {"com.github.bazel-contrib.rules-img.provenance.source": "build"}
      }
    ]
  },
  "runDetails": {
    "builder": {"id": "https://github.com/octo-org/app/.github/workflows/release.yml@refs/tags/v1.2.3"},
    "metadata": {"invocationId": "https://github.com/octo-org/app/actions/runs/4242424242/attempts/1"}
  }
}
```

Only one thing comes from the build: the base image the image was built on, if it was pulled with
a digest. It is an extra `resolvedDependencies` entry after the source, which the plugin marks
with `com.github.bazel-contrib.rules-img.provenance.source: build`. Treat it as asserted by the
build, like the SBOM. The plugin refuses build entries that look like a source (a `git+` URI, or a
`gitCommit` digest), and never lets them change the token-derived fields.

The provenance is made when `bazel run` pushes, never by a build action: it depends on the
workflow run, so it doesn't affect action keys or cache hits, and builds stay reproducible.

It needs keyless signing with a GitHub Actions OIDC token (from `github.com`, or a `ghe.com`
GitHub Enterprise Cloud with data residency). Requesting `provenance` fails, rather than producing
weaker provenance, if there is no token, if the token comes from another issuer (GitLab, Google,
GitHub Enterprise Server, ...), or if the plugin signs with `--key`. The Notation plugin can't make
provenance.

### SLSA levels with rules_img

The [SLSA build track](https://slsa.dev/spec/v1.0/levels) rates how hard provenance is to forge.

- **Build L1: provenance exists.** Any of the setups below.
- **Build L2: signed provenance, generated from the hosted build platform's claims.** This is what
  the `provenance` target gives in a normal `bazel run //app:push` on GitHub-hosted runners. It is
  exactly what running `actions/attest-build-provenance` in the same job gives.
- **Build L3: the provenance can't be forged by the build itself.** This needs the signing to
  happen where the build can't reach it. See [below](#reaching-slsa-build-l3).

**The L2 threat model, plainly:** everything in the job that runs `bazel run` can request the same
OIDC token: every action of the job, every Bazel rule, repository rule and tool that runs, the push
tool and the signer plugin. With it, any of them can sign an arbitrary SBOM, or arbitrary
provenance, with the job's identity, and a verifier can't tell it from the real one. L2 protects
against tampering after the build (in the registry, in transit), not against a compromised build.

### Reaching SLSA Build L3

L3 needs the provenance to be signed where the build can't reach it: in a separate job, defined by
a **reusable workflow** the build can't change, that gets only the image name and digest and runs
nothing of the caller's repository.

**rules_img can't do this today.** It signs and attests only while it pushes, inside `bazel run`,
in the job that built the image. There is no command that signs or attests an image that is
already in a registry, given only its digest. So the `provenance` target gives L2, not L3.

To reach L3 with an image that rules_img builds and pushes, let
[`actions/attest-build-provenance`](https://github.com/actions/attest-build-provenance) make the
provenance in a reusable workflow. Its provenance has the format that the `provenance` target
copies, so the [verification](#verifying-provenance) below is the same for both.

**The caller workflow**, in the repository that builds the image (`octo-org/app`):

```yaml
# .github/workflows/release.yml
name: Release
on:
  push:
    tags: ["v*"]
permissions: {}
jobs:
  build:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      packages: write   # push the image; no id-token: the build can't sign
    outputs:
      image: ${{ steps.push.outputs.image }}
      digest: ${{ steps.push.outputs.digest }}
    steps:
      - uses: actions/checkout@<commit-sha>  # pin actions by commit
      - name: Push
        id: push
        env:
          TOKEN: ${{ github.token }}
        run: |
          echo "$TOKEN" | docker login ghcr.io -u "$GITHUB_ACTOR" --password-stdin
          # --print=manifest prints <registry>/<repository>@sha256:... of the pushed image.
          ref=$(bazel run //app:push -- --print=manifest)
          test "$(printf '%s\n' "$ref" | wc -l)" -eq 1
          echo "image=${ref%@*}" >> "$GITHUB_OUTPUT"
          echo "digest=${ref#*@}" >> "$GITHUB_OUTPUT"
  provenance:
    needs: build
    permissions:
      id-token: write      # the signing identity, granted to the reusable workflow only
      attestations: write  # GitHub's attestation store
      packages: write      # push the attestation to the registry
    uses: octo-org/signing/.github/workflows/provenance.yml@<commit-sha>  # v1.0.0
    with:
      image: ${{ needs.build.outputs.image }}
      digest: ${{ needs.build.outputs.digest }}
```

The SBOMs are pushed along with the image. To also sign the image and attest its SBOMs, enable
signing in the build job as usual (it then needs `id-token: write`): those signatures stay at L2,
and verifiers of the provenance pin the reusable workflow, which the build job's identity can't
pose as.

**The reusable workflow**, in a repository that the build can't modify (`octo-org/signing`),
pinned by the caller by commit SHA:

```yaml
# .github/workflows/provenance.yml
name: Provenance by digest
on:
  workflow_call:
    inputs:
      image:
        description: The image, without tag or digest, such as ghcr.io/octo-org/app.
        type: string
        required: true
      digest:
        description: The digest to attest, sha256:...
        type: string
        required: true
permissions: {}
jobs:
  provenance:
    runs-on: ubuntu-latest   # GitHub-hosted: a fresh VM, shared with no other job
    permissions:
      id-token: write
      attestations: write
      packages: write
    steps:
      # No actions/checkout: nothing of the caller's repository is checked out or run.
      - name: Check the inputs
        env:
          IMAGE: ${{ inputs.image }}
          DIGEST: ${{ inputs.digest }}
        run: |
          [[ "$DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]] || { echo "not a digest: $DIGEST"; exit 1; }
          [[ "$IMAGE" =~ ^[a-z0-9.-]+(:[0-9]+)?/[a-z0-9._/-]+$ ]] || { echo "not an image name: $IMAGE"; exit 1; }
      - name: Log in to the registry
        env:
          TOKEN: ${{ github.token }}
        run: echo "$TOKEN" | docker login ghcr.io -u "$GITHUB_ACTOR" --password-stdin
      - uses: actions/attest-build-provenance@<commit-sha>  # pin by commit
        with:
          subject-name: ${{ inputs.image }}
          subject-digest: ${{ inputs.digest }}
          push-to-registry: true
```

Why the provenance job must not check out or run the caller's code: if it ran `bazel run` in the
caller's repository, the caller's `MODULE.bazel` would choose the signer plugin binary (and every
other tool that runs), so the build would control the signing identity again, and the job would be
no better than L2. Here, the only code that runs with the identity is the action, pinned by commit
in the reusable workflow.

**The resulting identity.** In a reusable workflow, Fulcio's certificate names the reusable
workflow: its subject alternative name (SAN), and the provenance's `builder.id`, are
`https://github.com/octo-org/signing/.github/workflows/provenance.yml@<ref>` (the
`job_workflow_ref` claim). The caller's repository, ref, commit and workflow are separate claims:
they are the certificate's source repository, ref, digest and build config extensions, and the
provenance's `externalParameters.workflow` and `resolvedDependencies[0]`. A verifier pins the
signer to the reusable workflow, and the source to the caller's repository.

**What L3 doesn't give you:**

- The SBOM's content is still asserted by the build. L3 makes the provenance trustworthy, not what
  the build says about itself.
- The image's digest comes from the build job. The provenance truthfully says which run of which
  repository and commit produced it, but a compromised build in that run could hand over any
  digest. That is SLSA's model: the build is attributed to its source, not proven to be correct.
- The reusable workflow is now part of what you trust: review it, keep it in a repository the
  build can't modify, and pin it, and the actions it uses, by commit.
- The provenance has no base image entry: the reusable workflow knows nothing about the build.

[`slsa-github-generator`](https://github.com/slsa-framework/slsa-github-generator)'s container
workflow (`generator_container_slsa3.yml`) is another alternative: a ready-made reusable workflow
that makes L3 provenance for a digest your build outputs. It writes its provenance in its own
format (cosign's tag scheme, with its own builder ID), so policies differ from the ones below.

Open questions for the maintainers:

- Should rules_img be able to sign and attest an image that is already pushed, given only its
  digest, with the same signer plugins and targets (including `sbom_attestations`, and
  `provenance` from a reusable workflow's token), as a prebuilt binary that needs no workspace?
- Should rules_img ship an official reusable workflow for it, so that users pin and trust one
  reviewed workflow instead of writing their own?

### Verifying provenance

Verify by digest. For L2, pin the identity to the workflow that ran `bazel run`; for L3, to the
reusable workflow, and the source repository separately. The commands are the same for the
provenance of the `provenance` target and that of `actions/attest-build-provenance`.

**cosign** (3.x still needs `--new-bundle-format` for bundles stored as referrers):

```shell
# L2: signed by the release workflow of octo-org/app, from a tag.
cosign verify-attestation --new-bundle-format --type https://slsa.dev/provenance/v1 \
  --certificate-identity-regexp '^https://github\.com/octo-org/app/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/octo-org/app@sha256:... \
  | jq -r .payload | base64 -d | jq .predicate

# L3: attested by the pinned reusable workflow, for a build of octo-org/app.
cosign verify-attestation --new-bundle-format --type https://slsa.dev/provenance/v1 \
  --certificate-identity https://github.com/octo-org/signing/.github/workflows/provenance.yml@refs/tags/v1.0.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository octo-org/app \
  ghcr.io/octo-org/app@sha256:...
```

**GitHub CLI**, which checks the provenance the way it checks `actions/attest-build-provenance`'s:

```shell
# L2
gh attestation verify oci://ghcr.io/octo-org/app@sha256:... --bundle-from-oci \
  --repo octo-org/app \
  --signer-workflow octo-org/app/.github/workflows/release.yml \
  --source-ref refs/tags/v1.2.3 \
  --deny-self-hosted-runners

# L3: --signer-digest pins the reusable workflow's commit.
gh attestation verify oci://ghcr.io/octo-org/app@sha256:... --bundle-from-oci \
  --repo octo-org/app \
  --signer-workflow octo-org/signing/.github/workflows/provenance.yml \
  --signer-digest <commit-sha> \
  --source-ref refs/tags/v1.2.3 \
  --deny-self-hosted-runners
```

**Kyverno**, with an `ImageValidatingPolicy` that verifies the provenance and checks what it says
(here for L3; for L2, use the release workflow as the `subject`). `extractPayload` returns the
in-toto statement, so the provenance is its `predicate`:

```yaml
apiVersion: policies.kyverno.io/v1beta1
kind: ImageValidatingPolicy
metadata:
  name: require-slsa-provenance
spec:
  validationActions: [Deny]
  webhookConfiguration:
    timeoutSeconds: 30
  matchConstraints:
    resourceRules:
      - apiGroups: [""]
        apiVersions: ["v1"]
        operations: ["CREATE", "UPDATE"]
        resources: ["pods"]
  matchImageReferences:
    - glob: "ghcr.io/octo-org/app*"
  attestors:
    - name: signing
      cosign:
        keyless:
          identities:
            - issuer: https://token.actions.githubusercontent.com
              subject: https://github.com/octo-org/signing/.github/workflows/provenance.yml@refs/tags/v1.0.0
          additionalExtensions:
            githubWorkflowRepository: octo-org/app
        ctlog:
          url: https://rekor.sigstore.dev
  attestations:
    - name: provenance
      intoto:
        type: https://slsa.dev/provenance/v1
  validations:
    - expression: >-
        images.containers.map(image, verifyAttestationSignatures(image, attestations.provenance, [attestors.signing])).all(e, e > 0)
      message: the image has no SLSA provenance signed by the signing workflow
    - expression: >-
        images.containers.map(image, extractPayload(image, attestations.provenance).predicate.buildDefinition).all(b,
          b.externalParameters.workflow.repository == "https://github.com/octo-org/app" &&
          b.externalParameters.workflow.ref.startsWith("refs/tags/v") &&
          b.internalParameters.github.runner_environment == "github-hosted")
      message: the image wasn't built from a release tag of octo-org/app on a GitHub-hosted runner
```

`kyverno apply` (the CLI) needs images pinned by digest in the resources it checks: only the
admission controller resolves tags to digests.

**Without a real keyless run, check what you can locally:** `oras discover` lists the provenance
referrer (artifact type `application/vnd.dev.sigstore.bundle.v0.3+json`, annotation
`dev.sigstore.bundle.predicateType=https://slsa.dev/provenance/v1`) next to the signature.

## Reference

### How a base image's SBOM is found

The image rules walk up `base` to the nearest base image with an SBOM. A base image built in the
same build has its own generated SBOM. Among the referrers of a pulled base image, these count as
an SBOM:

- an artifact whose type is a CycloneDX or SPDX media type (`application/vnd.cyclonedx+json`,
  `application/spdx+json`, `sbom/cyclone-dx`, ...);
- an in-toto attestation or sigstore bundle with a CycloneDX or SPDX predicate (`cosign attest
  --new-bundle-format --type cyclonedx`);
- a layer of a cosign attestation tag (`sha256-<hex>.att`) whose `predicateType` is CycloneDX or
  SPDX (`cosign attest --type spdxjson`);
- a layer of a BuildKit attestation manifest whose `in-toto.io/predicate-type` is one.

The SBOMs of the platform manifest come first, then those of the index it was selected from; the
first readable one wins. With both formats configured, each SBOM builds on a base SBOM in its own
format if there is one. Signatures of base image SBOMs are not checked at build time: pull them too
(`referrer_artifact_types`) and verify them with your policy.

Cosign's tag-scheme artifacts aren't listed by the registry's referrers API, so rules_img checks
that every layer of one names the manifest its tag is named after (in its signed payload) before
attributing it. Registries without the referrers API keep their referrers in an index tagged
`sha256-<hex>`, which rules_img reads when the API answers `404`.

### Image indexes

A multi-platform image gets an SBOM per platform manifest, and one for the index, which lists the
manifests (with their platforms) and links to their SBOMs. Pushing the index pushes all of them.

### Providers and output groups

In `@rules_img//img:providers.bzl`:

- `ImageSbomInfo`: an image's SBOMs by format (`"cyclonedx"`, `"spdx"`), and for an index those of
  its manifests.
- `ReferrersInfo`: every automatic referrer to push with an image.
- `PulledReferrersInfo`: the referrers of a pulled image, by the digest of the manifest they refer
  to (`referrers.get(digest, [])`), each a `ReferrerInfo` with its artifact type, annotations, layer
  annotations, `cosign_tag` and `manifest` (an `ImageManifestInfo`, whose blobs are always
  downloaded, even for a shallow pull).

Output groups: `sbom` (on images and pushes, see [above](#look-at-the-sboms-before-pushing)) and
`layer_scans` (on images).

### Writing your own toolchain

`rules_img_sbom` is one implementation of `@rules_img//img:automatic_referrers_toolchain_type`. A
toolchain of that type can attach any artifacts to every image (provenance, VEX documents, scan
results): it returns an `AutomaticReferrersToolchainInfo` with a `generate` function, called for
every image, and optionally `scan_layer` (called once per layer) and `for_destination` (called per
push destination). See
[`automatic_referrers_info.bzl`](/img/private/providers/automatic_referrers_info.bzl) for the
contract and `@rules_img_sbom//sbom:toolchain.bzl` for an example. Only one toolchain of the type is
selected; to combine generators, write one that runs all of them.
