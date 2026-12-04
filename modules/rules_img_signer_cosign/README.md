# rules_img_signer_cosign

A [rules_img](https://github.com/bazel-contrib/rules_img) signer plugin that
produces Sigstore (cosign) signatures using `sigstore-go`. It implements the
`sign-oci-artifact` subprocess protocol: it reads the subject OCI descriptor on
stdin and writes an OCI image layout tar — a Sigstore **bundle** (media type
`application/vnd.dev.sigstore.bundle.v0.3+json`) — on stdout. `img deploy` then
pushes that artifact as an OCI 1.1 referrer of the signed image.

The plugin **never talks to a container registry** (that is `img deploy`'s job);
it may reach Fulcio, Rekor, and an RFC3161 timestamp authority, which are signing
infrastructure. Its command-line flags, defaults, descriptions, and environment
variables mirror the real [`cosign sign`](https://github.com/sigstore/cosign)
CLI wherever they apply to a registry-less signer (see
[cosign parity](#cosign-parity) for what is and isn't supported and why).

This is an **independent Bazel module**.

## Usage

```python
bazel_dep(name = "rules_img_signer_cosign", version = "<version>")
```

```python
load("@rules_img//img:signing.bzl", "signing_config")

signing_config(
    name = "cosign",
    tool = "@rules_img_signer_cosign",  # short form -> the plugin binary
    # Keyless by default; needs an OIDC token at deploy time. Or pass --key.
    args = ["--tlog-upload=true"],
)
```

`@rules_img_signer_cosign` resolves to a prebuilt binary for released versions
(zero configuration — the published module needs no Go toolchain), or a
source-built `go_binary` when the module comes from a checkout of the rules_img
repository. The `args` list holds the plugin flags documented below; `img deploy`
invokes the plugin as `<tool> sign-oci-artifact <args...>` and passes the ambient
process environment through to it (so `$COSIGN_PASSWORD`, `$SIGSTORE_ID_TOKEN`,
`$SIGSTORE_*`, the CI's ambient OIDC credentials, etc. reach the plugin).

### Common configurations

Keyless (ephemeral key certified by Fulcio, logged in Rekor) — the default. Like
`cosign sign`, the plugin fetches the OIDC token at deploy time from the CI
environment ([ambient credentials](#ambient-oidc-credentials): GitHub Actions,
Google Cloud, or a token file), or takes one from `$SIGSTORE_ID_TOKEN`. It never
runs an interactive browser flow:

```python
signing_config(
    name = "keyless",
    tool = "@rules_img_signer_cosign",
    # The OIDC token is obtained from the environment at deploy time.
)
```

Key-based with a local cosign key (offline, no transparency log):

```python
signing_config(
    name = "key",
    tool = "@rules_img_signer_cosign",
    args = [
        "--key=/keys/cosign.key",   # encrypted key -> set $COSIGN_PASSWORD
        "--tlog-upload=false",
    ],
)
```

Key-based, with a timestamp authority and signed annotations:

```python
signing_config(
    name = "timestamped",
    tool = "@rules_img_signer_cosign",
    args = [
        "--key=/keys/cosign.key",
        "--timestamp-server-url=https://freetsa.org/tsr",
        "-a=build-system=bazel",
        "-a=env=prod",
    ],
)
```

### Signing a release

With a `signing_config` referencing this plugin, enable signing on the push at
deploy time. In GitHub Actions, the keyless flow only needs the job to be allowed
to request an OIDC token. The plugin fetches it itself, so no token has to be
exported:

```yaml
jobs:
  release:
    permissions:
      id-token: write   # lets the plugin request a Sigstore OIDC token
      contents: read
    steps:
      # ...
      - run: |
          bazel run //path/to:push \
            --@rules_img//img/settings:sign=enabled \
            --@rules_img//img/settings:sign_setting=//path/to:keyless
```

Elsewhere, pass a token explicitly via `$SIGSTORE_ID_TOKEN` (or
`--identity-token`), or rely on another [ambient
provider](#ambient-oidc-credentials).

### Verifying

`rules_img` stores the signature as an **OCI 1.1 referrer**, not as cosign's
legacy `sha256-<digest>.sig` tag. Stock `cosign verify` discovers signatures via
that tag scheme by default, so it will not find a referrer-attached signature;
referrer-based discovery on `cosign verify` has evolved across cosign versions
and may require a recent cosign and/or extra flags. Check the
[cosign documentation](https://docs.sigstore.dev/) for how *your* version
discovers OCI 1.1 referrers, then verify by digest, e.g.:

```bash
cosign verify \
  --certificate-identity-regexp '.*' \
  --certificate-oidc-issuer-regexp '.*' \
  ghcr.io/myorg/myapp@sha256:...
```

Tighten the identity and issuer matchers to the values you actually trust.
Alternatively, list the attached signatures directly through the registry's
Referrers API (e.g. `oras discover`) and validate the Sigstore bundle yourself.

---

## Manual

### NAME

`cosign sign-oci-artifact` — produce a Sigstore signature bundle for an OCI
subject descriptor.

### SYNOPSIS

```
cosign sign-oci-artifact [keyless]
    [--identity-token TOKEN|FILE]
    [--oidc-provider NAME | --oidc-disable-ambient-providers]
    [--fulcio-url URL] [--signing-algorithm ALG]
    [--rekor-url URL] [--tlog-upload[=true|false]]
    [--timestamp-server-url URL]
    [-a KEY=VALUE ...]
    [--record-creation-timestamp]

cosign sign-oci-artifact --key FILE|KMS-URI
    [--certificate FILE] [--certificate-chain FILE]
    [--rekor-url URL] [--tlog-upload[=true|false]]
    [--timestamp-server-url URL]
    [-a KEY=VALUE ...]
    [--record-creation-timestamp]
```

The subject descriptor JSON is read from stdin; the signature bundle OCI layout
tar is written to stdout. Diagnostics go to stderr. `attest-oci-artifact` and
`provenance-oci-artifact` take the same options (see
[attestations](#attestations) and [SLSA provenance](#slsa-provenance)).

### DESCRIPTION

Two signing modes are selected by the presence of `--key`:

- **Keyless (default).** An ephemeral key is generated, certified by Fulcio using
  an OIDC identity token, and the signature is (by default) uploaded to the Rekor
  transparency log. The bundle embeds the Fulcio certificate. The OIDC token
  comes from `--identity-token`, `$SIGSTORE_ID_TOKEN`, or an ambient provider
  (see [Ambient OIDC credentials](#ambient-oidc-credentials)); the plugin does
  **not** run an interactive OAuth/device flow.
- **Key-based (`--key`).** Signs with a local private key or a cloud KMS key.
  Encrypted cosign keys (`ENCRYPTED SIGSTORE PRIVATE KEY`, as produced by
  `cosign generate-key-pair`) are decrypted with `$COSIGN_PASSWORD`. A KMS URI
  (`awskms://`, `gcpkms://`, `azurekms://`, `hashivault://`) signs with a key
  held in the provider; any other `scheme://` reference is delegated to a
  `sigstore-kms-<scheme>` plugin binary on `PATH`. The bundle carries the bare
  public key, or a caller-supplied certificate when
  `--certificate`/`--certificate-chain` is given.

In both modes the signed content is a DSSE-wrapped in-toto Statement whose
subject is the signed image's manifest digest, with predicate type
`https://sigstore.dev/cosign/sign/v1`. This is exactly what `cosign sign
--new-bundle-format` produces, so a released `cosign verify` accepts it (cosign
has no verification path for a bare message-signature in a bundle).

### ATTESTATIONS

`cosign attest-oci-artifact` takes the same options. It reads a JSON request on
stdin, `{"subject": <descriptor>, "predicate_type": "...", "predicate": {...}}`,
and writes the bundle of a DSSE-wrapped in-toto Statement about the subject with
that predicate, as `cosign attest --new-bundle-format --type <predicate type>
--predicate <file>` does. Its referrer carries the annotations
`dev.sigstore.bundle.content=dsse-envelope` and
`dev.sigstore.bundle.predicateType=<predicate type>`. `img deploy` runs it for
the `sbom_attestations` target of a `signing_config`, attesting each SBOM among
the referrers about the image it describes (predicate type
`https://cyclonedx.org/bom` or `https://spdx.dev/Document/v<version>`):

```
cosign verify-attestation --new-bundle-format --type https://cyclonedx.org/bom \
  --key cosign.pub ghcr.io/you/image@sha256:<image-digest>
```

### SLSA PROVENANCE

`cosign provenance-oci-artifact` takes the same options, and makes signed
[SLSA build provenance](https://slsa.dev/provenance/v1) about the subject, as
`actions/attest-build-provenance` does. `img deploy` runs it for the
`provenance` target of a `signing_config`. It reads a JSON request on stdin,
`{"subject": <descriptor>, "build_dependencies": [<resource descriptor>, ...]}`.
There is no predicate in it: the plugin generates the predicate from the
**claims of the OIDC token it signs with**, the token that Fulcio certifies. So
the provenance agrees with the certificate's extensions by construction, and no
environment variable (`GITHUB_*`) can change it.

The predicate is the one `actions/attest-build-provenance` makes: `buildType`
`https://actions.github.io/buildtypes/workflow/v1`, with
`externalParameters.workflow {ref, repository, path}`,
`internalParameters.github {event_name, repository_id, repository_owner_id, runner_environment}`,
`resolvedDependencies[0] = {uri: "git+<server>/<repository>@<ref>", digest: {gitCommit: <sha>}}`,
`runDetails.builder.id = <server>/<job_workflow_ref>` and
`runDetails.metadata.invocationId = <server>/<repository>/actions/runs/<run_id>/attempts/<run_attempt>`.
The server URL comes from the token's issuer
(`https://token.actions.githubusercontent.com` is `https://github.com`,
`https://token.actions.<name>.ghe.com` is `https://<name>.ghe.com`), not from
`$GITHUB_SERVER_URL`. In a reusable workflow, `builder.id` names the reusable
workflow (`job_workflow_ref`), while the workflow parameters and the source are
the caller's.

`build_dependencies` are what only the build knows, such as the base image. They
are appended to `resolvedDependencies`, each annotated with
`com.github.bazel-contrib.rules-img.provenance.source: build`. A build
dependency that looks like a source (a `git+` URI, or a `git*` digest) is
refused.

It fails, rather than making weaker provenance, unless it signs keyless with a
GitHub Actions token: with `--key`, without a token, with a token of another
issuer (GitLab, Google, GitHub Enterprise Server, ...), or with a token that
lacks one of the claims above. Check what it made with:

```
cosign verify-attestation --new-bundle-format --type https://slsa.dev/provenance/v1 \
  --certificate-identity https://github.com/<owner>/<repo>/.github/workflows/<workflow>.yml@<ref> \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/you/image@sha256:<image-digest>
gh attestation verify oci://ghcr.io/you/image@sha256:<image-digest> \
  --repo <owner>/<repo> --bundle-from-oci
```

See [supply chain security](/docs/supply-chain.md#build-provenance-and-slsa)
for the SLSA levels this reaches, and their threat models.

### OPTIONS

```
--key string
        Path to a PEM-encoded private key file (ECDSA, RSA, or ED25519), or a
        KMS URI (awskms://, gcpkms://, azurekms://, hashivault://) (or
        $RULES_IMG_COSIGN_KEY). Encrypted cosign/sigstore private keys are
        decrypted with $COSIGN_PASSWORD. If unset, sign keyless via
        Fulcio/OIDC.

--identity-token string
        identity token to use for certificate from fulcio. the token or a
        path to a file containing the token is accepted (or $SIGSTORE_ID_TOKEN).
        If unset, an ambient OIDC provider is used when one is available.

--oidc-provider string
        Specify the provider to get the OIDC token from (Optional). If unset,
        all options will be tried. Options include: [github-actions, envvar,
        filesystem, google-workload-identity, google-impersonate] (or
        $RULES_IMG_COSIGN_OIDC_PROVIDER).

--oidc-disable-ambient-providers
        Disable ambient OIDC providers. When true, ambient credentials will
        not be read (or $RULES_IMG_COSIGN_OIDC_DISABLE_AMBIENT_PROVIDERS).

--fulcio-url string
        address of sigstore PKI server (or $SIGSTORE_FULCIO_URL). Used for
        keyless signing. (default "https://fulcio.sigstore.dev")

--signing-algorithm string
        signing algorithm for the ephemeral keyless key: one of ecdsa-p256,
        ecdsa-p384, ecdsa-p521, rsa-2048, rsa-3072, rsa-4096, ed25519.
        (default "ecdsa-p256"; ed25519 may be rejected by Fulcio)

--rekor-url string
        address of rekor transparency log server (or $SIGSTORE_REKOR_URL).
        (default "https://rekor.sigstore.dev")

--tlog-upload
        whether to upload the signature to the Rekor transparency log.
        (default true)

--timestamp-server-url string
        URL of an RFC3161 timestamp authority. When set, a signed timestamp
        is obtained and embedded in the bundle.

--certificate string
        path to the X.509 certificate in PEM format to include in the OCI
        signature (used with --key).

--certificate-chain string
        path to a list of CA X.509 certificates in PEM format used to build
        the certificate chain for the signing certificate, ordered from the
        intermediate CA that issued the signing certificate towards (but not
        including) the root. Included in the OCI signature (used with --key).

-a, --annotations key=value
        extra key=value pairs to sign (repeatable; recorded as annotations on
        the signed in-toto statement subject, matching cosign's -a).

--record-creation-timestamp
        set the org.opencontainers.image.created annotation on the signature
        artifact to the signing time. Off by default for reproducible
        signatures; honors $SOURCE_DATE_EPOCH. (default false)

-h, --help
        print usage and exit.
```

### ENVIRONMENT

```
SIGSTORE_ID_TOKEN
        OIDC token (or a path to a file containing one) used to authenticate
        to Fulcio. Fallback for --identity-token.

ACTIONS_ID_TOKEN_REQUEST_URL, ACTIONS_ID_TOKEN_REQUEST_TOKEN
        Set by GitHub Actions for jobs with `permissions: id-token: write`;
        used by the github-actions ambient provider.

GOOGLE_SERVICE_ACCOUNT_NAME
        Service account to impersonate with the google-impersonate ambient
        provider.

RULES_IMG_COSIGN_OIDC_PROVIDER
        Fallback for --oidc-provider.

RULES_IMG_COSIGN_OIDC_DISABLE_AMBIENT_PROVIDERS
        Fallback for --oidc-disable-ambient-providers (true/false).

RULES_IMG_COSIGN_KEY
        Signing key reference (PEM file path or KMS URI). Fallback for --key.

COSIGN_PASSWORD
        Password used to decrypt an encrypted --key PEM. cosign prompts on
        stdin; this plugin is non-interactive and treats an unset value as
        empty.

SIGSTORE_FULCIO_URL
        Fulcio base URL. Used when --fulcio-url is not passed explicitly.

SIGSTORE_REKOR_URL
        Rekor base URL. Used when --rekor-url is not passed explicitly.

SOURCE_DATE_EPOCH
        Seconds since the Unix epoch used as the creation time when
        --record-creation-timestamp is set (reproducible-builds.org).
```

Precedence for the Fulcio/Rekor URLs is: explicit flag > environment variable >
built-in default.

When `--key` is a KMS URI, the provider authenticates using its own standard
credential environment (e.g. `AWS_*` / instance role for `awskms://`,
`GOOGLE_APPLICATION_CREDENTIALS` for `gcpkms://`, `AZURE_*` for `azurekms://`,
`VAULT_ADDR`/`VAULT_TOKEN` for `hashivault://`). The plugin inherits the ambient
environment from `img deploy`, so those variables reach the provider unchanged.

### EXIT STATUS

`0` on success. Non-zero with a `cosign-plugin:` diagnostic on stderr if flag
parsing, key loading, or signing fails.

### EXAMPLES

Keyless in GitHub Actions (job has `permissions: id-token: write`):

```
img deploy ... # signing_config passes no extra args; the token is fetched
```

Keyless with a token minted some other way:

```
SIGSTORE_ID_TOKEN=$(mint-oidc-token) \
  img deploy ...
```

Offline key-based signing, reproducible:

```
args = ["--key=cosign.key", "--tlog-upload=false"]
# $COSIGN_PASSWORD set in the environment
```

Key-based with your own certificate and an RFC3161 timestamp:

```
args = [
    "--key=signing.key",
    "--certificate=signing.crt",
    "--certificate-chain=ca-chain.pem",
    "--timestamp-server-url=https://freetsa.org/tsr",
]
```

Cloud KMS key (credentials come from the provider's standard environment):

```
args = ["--key=awskms:///alias/my-signing-key"]
# or gcpkms://projects/P/locations/L/keyRings/R/cryptoKeys/K/cryptoKeyVersions/V
```

### AMBIENT OIDC CREDENTIALS

For keyless signing, the identity token is resolved in this order:

1. `--identity-token` (a token, or a path to a file containing one).
2. The provider named by `--oidc-provider`, if set, and nothing else.
3. `$SIGSTORE_ID_TOKEN` (a token, or a path to a file containing one).
4. Unless `--oidc-disable-ambient-providers` is set, each available ambient
   provider in the order below. If a provider fails, the next is tried.

| provider | used when | token source |
|---|---|---|
| `github-actions` | `$ACTIONS_ID_TOKEN_REQUEST_URL` and `$ACTIONS_ID_TOKEN_REQUEST_TOKEN` are set (GitHub Actions job with `permissions: id-token: write`) | The Actions OIDC token endpoint, `audience=sigstore`. Retries transient failures. |
| `envvar` | `$SIGSTORE_ID_TOKEN` is set | The variable. Only useful with `--oidc-provider=envvar`; step 3 covers it otherwise. |
| `filesystem` | `/var/run/sigstore/cosign/oidc-token` exists (e.g. a projected Kubernetes service account token) | The file. |
| `google-workload-identity` | Running on Google Cloud (GCE, GKE, Cloud Run; detected via the metadata server) | An ID token for the attached service account, from Application Default Credentials. |
| `google-impersonate` | `$GOOGLE_SERVICE_ACCOUNT_NAME` is set | An ID token for that service account, obtained by impersonating it with Application Default Credentials (requires `roles/iam.serviceAccountOpenIdTokenCreator`). |

The provider names and the order (GitHub first, so a self-hosted GitHub runner on
Google Cloud uses its GitHub identity) are those of `cosign sign`. Unlike cosign,
an explicit `$SIGSTORE_ID_TOKEN` takes precedence over automatically detected
ambient providers. As in cosign, it doesn't take precedence over a provider named
with `--oidc-provider` (or `$RULES_IMG_COSIGN_OIDC_PROVIDER`). The
token is fetched when the plugin runs, so it can't expire during a long build the
way a token exported before `bazel run` can.

Off Google Cloud, detecting `google-workload-identity` probes the metadata
server, which can add up to ~2s when no other provider is available. Pass
`--oidc-provider` or `--oidc-disable-ambient-providers` to skip detection.

### NOTES

- The bundle is always the new-format Sigstore bundle v0.3 (equivalent to cosign
  `--new-bundle-format`); there is no legacy signature layout. Its content is a
  DSSE envelope over an in-toto Statement — technically an *attestation* — which
  is the only new-bundle shape a released `cosign verify` can verify. (cosign has
  no verification path for a bare message-signature bundle.)
- The signed Statement records only the subject **digest** (plus any
  `--annotations`); no image reference is included, because the plugin only
  receives the subject descriptor.
- Reproducibility caveat: uploading to Rekor (`--tlog-upload`) or embedding a TSA
  timestamp records observer timestamps, so those signatures are not bit-for-bit
  reproducible even with `--record-creation-timestamp` unset.

### VERIFYING

`rules_img` attaches the bundle as an **OCI 1.1 referrer** of the image. Verify
by digest with a recent cosign (v3.x), which discovers the referrer and accepts
the DSSE/in-toto bundle with its default flags:

```
cosign verify --key cosign.pub ghcr.io/you/image@sha256:<image-digest>
```

Verifying by tag (`:latest`) works too when the registry exposes referrers.

---

## cosign parity

Flag names, defaults, and descriptions track `cosign sign` for the features that
make sense in a registry-less, non-interactive signer. A few `cosign sign` flags
are deprecated on cosign `main` in favor of a TUF-provided `signing-config`
(`--fulcio-url`, `--rekor-url`) or were historically renamed (`--tlog-upload` vs
`--upload`, `--timestamp-server-url` vs `--rfc3161-timestamp`). This plugin keeps
the **stable, familiar cosign v2 names** and does not depend on TUF/signing-config.

`--key` accepts the same references cosign does — a PEM file or a cloud KMS URI
(`awskms://`, `gcpkms://`, `azurekms://`, `hashivault://`); other `scheme://`
references fall through to a `sigstore-kms-<scheme>` plugin binary. The only
cosign `--key` form not supported is `k8s://` (Kubernetes secret), which would
require a Kubernetes client and cluster access.

Deliberately **not** supported, with the reason:

| cosign feature | why it is out of scope |
|---|---|
| `--upload`, `--output-*`, `--bundle`, `--registry-*`, `--allow-*-registry`, `--k8s-keychain`, `--registry-referrers-mode` | The plugin never contacts a registry. `img deploy` owns all registry I/O, auth, and referrers writing — the bundle is simply this plugin's stdout. |
| `--recursive` / `-r` | Multi-arch fan-out is decided by `img deploy`, which invokes the signer once per subject descriptor. |
| `--oidc-issuer`, `--oidc-client-id`, `--oidc-client-secret-file`, `--oidc-redirect-url`, `--fulcio-auth-flow` | The plugin runs headless; it cannot open a browser or run a device flow. Use an [ambient provider](#ambient-oidc-credentials) or supply a token via `--identity-token`/`$SIGSTORE_ID_TOKEN` (equivalent to cosign's `token` flow). |
| `spiffe` and `buildkite-agent` ambient OIDC providers | Each needs a large client library (go-spiffe, the Buildkite agent API). Mint the token yourself and pass it via `$SIGSTORE_ID_TOKEN`. |
| `--sk`, `--slot` (hardware/PIV/PKCS#11) | sigstore-go has no PIV/PKCS#11 support; it needs cgo (hostile to hermetic Go builds) and a physically-present token + PIN, which a non-interactive `img deploy` subprocess cannot provide. |
| `k8s://` references in `--key` | Reading a key from a Kubernetes secret needs a Kubernetes client and cluster credentials; use a KMS URI or a file instead. |
| `--signing-config`, `--use-signing-config`, `--trusted-root`, `TUF_*` | Service URLs and trust roots are configured explicitly via `--fulcio-url`/`--rekor-url` instead of a TUF client, avoiding that dependency/network surface. |
| `--yes` / `-y`, `--insecure-skip-verify` | The plugin is always non-interactive (nothing to confirm), and SCT verification is no longer performed during signing. |
| `--timestamp-client-cert`/`-key`/`-cacert`, `--timestamp-server-name` (TSA mTLS) | Deferred; add only if a target TSA requires mutual TLS. |

---

## Building from source (git_override / local path)

Released versions need none of this: the published archive contains only the
Starlark needed to download the prebuilt plugin binary — no Go sources, no
`rules_go`, no `gazelle`, no Go toolchain. Building from source therefore means
building from a checkout of the [rules_img
repository](https://github.com/bazel-contrib/rules_img) (`git_override` or a
local path), not from the BCR archive.

`sigstore-go` pulls proto-heavy transitive dependencies whose `.proto` sources
do not build cleanly under gazelle's proto generation. Because `gazelle_override`
is a **root-module-only** tag, such a source build requires adding the following
to your **root** `MODULE.bazel`:

```python
go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")
go_deps.gazelle_override(
    directives = ["gazelle:go_generate_proto false"],
    path = "github.com/sigstore/rekor-tiles/v2",
)
go_deps.gazelle_override(
    directives = ["gazelle:go_generate_proto false"],
    path = "github.com/google/certificate-transparency-go",
)
```
