"""Public API for loading container images into a daemon.

The `image_load` rule creates an executable target that loads container images into a local daemon (containerd, Docker, or Podman).

## Example

```python
load("@rules_img//img:image.bzl", "image_manifest")
load("@rules_img//img:load.bzl", "image_load")
load("@rules_img//img:layer.bzl", "image_layer")

# Create a simple layer
image_layer(
    name = "app_layer",
    srcs = {
        "/app/hello.txt": "hello.txt",
    },
)

# Build an image
image_manifest(
    name = "my_image",
    base = "@alpine",
    layers = [":app_layer"],
)

# Preferred: the same registry/repository/tag split as image_push. The loaded
# image name is reconstructed as "my-registry.example.com/my-app:latest".
image_load(
    name = "load",
    image = ":my_image",
    registry = "my-registry.example.com",
    repository = "my-app",
    tag = "latest",
)

# Without registry/repository, pass the entire reference in tag (as in rules_oci).
image_load(
    name = "load_legacy",
    image = ":my_image",
    tag = "my-app:latest",
)

# Load with multiple full-reference tags
image_load(
    name = "load_multi",
    image = ":my_image",
    tag_list = ["my-app:latest", "my-app:v1.0.0"],
)

# A registry that includes a port works like any other registry.
image_load(
    name = "load_with_port",
    image = ":my_image",
    registry = "docker.mycompany.tld:1234",
    repository = "my-app",
    tag = "latest",
)
```

Use the split form to share the same registry and repository with `image_push`.

Then run:
```bash
# Load the image into your local daemon
bazel run //:load
```

## Image names

`image_load` keeps short names such as `my-app:dev` in its output and in
`manifest.json`'s `RepoTags`. A name without a tag defaults to `:latest`.
Invalid image references fail the build.

Docker looks up images in its containerd store by a fully qualified name.
For example, Docker looks up `my-app:dev` as `docker.io/library/my-app:dev`
and `team/sub/my-app:dev` as `docker.io/team/sub/my-app:dev`. This is a local
storage key, not a request to contact Docker Hub.

The `tarball` output group, the `docker-save` sink, `daemon = "tar"` and the
stream sent to `docker image load` use that key for `io.containerd.image.name`
in `index.json`. This does not change `org.opencontainers.image.ref.name`
(which honors `oci_ref_name`) or `com.apple.containerization.image.name`.
Docker-save archives keep that qualified annotation even if a non-Docker
consumer reads the TAR file. Consumers using `RepoTags` or the OCI ref-name
annotation still see those fields as before; a consumer using
`io.containerd.image.name` sees the qualified storage key. This is distinct
from streaming directly to a non-Docker daemon.

Qualification applies to tagged names only. Digest references, including
`my-app:dev@sha256:…`, keep their spelling; they are not converted into a tag
alias. This does not guarantee a daemon will accept them as load names.

When loading directly into Docker's containerd store, `image_load` uses the
same qualified key. Explicit `daemon = "containerd"` loads and streams to
non-Docker daemons keep the configured names instead.

## Platform Selection

When running the load target, you can use the `--platform` flag to filter which platforms to load from multi-platform images:

```bash
# Load all platforms (default)
bazel run //path/to:load_target

# Load only linux/amd64
bazel run //path/to:load_target -- --platform linux/amd64
```

**Note**: Docker daemon only supports loading a single platform at a time. If multiple platforms are specified with Docker, an error will be returned.
"""

load("//img/private:load.bzl", _image_load = "image_load")
load("//img/private:load_spec.bzl", _image_load_spec = "image_load_spec")

image_load = _image_load
image_load_spec = _image_load_spec
