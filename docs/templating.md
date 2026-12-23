# Templating and Stamping

The `image_manifest`, `image_index`, `image_push`, and `image_load` rules support Go templates for dynamic configuration. This feature enables flexible image naming and metadata based on build settings and Bazel's workspace status (stamping).

## Overview

Templates allow you to:
- Use different registries/repositories for different environments (dev, staging, prod)
- Include version information from your build system
- Add git commit hashes or timestamps to tags and labels
- Create conditional logic for tag naming
- Inject dynamic metadata into container labels, environment variables, and annotations

## Basic Templating with Build Settings

### 1. Define String Flags

First, create string flags using `bazel_skylib`:

```starlark
load("@bazel_skylib//rules:common_settings.bzl", "string_flag")

string_flag(
    name = "environment",
    build_setting_default = "dev",
)

string_flag(
    name = "region",
    build_setting_default = "us-east-1",
)
```

### 2. Use Templates in image_push

Reference the flags in your `image_push` rule:

```starlark
load("@rules_img//img:push.bzl", "image_push")

image_push(
    name = "push",
    image = ":my_image",

    # Use Go template syntax
    registry = "{{.region}}.registry.example.com",
    repository = "myapp/{{.environment}}",
    tag_list = [
        "latest",
        "{{.environment}}-latest",
    ],

    # Map build settings
    build_settings = {
        "environment": ":environment",
        "region": ":region",
    },
)
```

### 3. Override at Build Time

```bash
# Use default values (dev, us-east-1)
bazel run //:push

# Override for production
bazel run //:push --//:environment=prod --//:region=eu-west-1
```

This would push to:
- Registry: `eu-west-1.registry.example.com`
- Repository: `myapp/prod`
- Tags: `latest`, `prod-latest`

## Stamping with Workspace Status

Stamping allows you to include dynamic build information like git commits, timestamps, and version numbers in your container tags, labels, environment variables, and annotations.

### Requirements for Stamping

Stamping behavior is controlled at two levels:

1. **Global setting** (`--@rules_img//img/settings:stamp`): Controls the default behavior for all targets
   - `"auto"` (default): Stamps when Bazel's `--stamp` flag is set and templates contain `{{}}` placeholders
   - `"force"`: Always stamps if templates contain `{{}}` placeholders, ignoring Bazel's `--stamp` flag
   - `"disabled"`: Never stamps

2. **Target level** (`stamp` attribute): Overrides the global setting for a specific target
   - `"auto"` (default): Defers to the global setting
   - `"force"`: Always stamp if templates contain `{{}}` placeholders, ignoring Bazel's `--stamp` flag
   - `"disabled"`: Never include stamp information

### Configure Workspace Status

Create a script that outputs key-value pairs:

```bash
#!/usr/bin/env bash
# File: workspace_status.sh

# Variables prefixed with STABLE_ are included in the cache key.
# If their value changes, the target must be rebuilt.
# Only use for values that rarely update for better performance.
echo "STABLE_CONTAINER_VERSION_TAG v1.2.3"

# Variables without STABLE_ prefix are volatile.
# These variables are not included in the cache key.
# If their values changes, a target may still include
# a stale value from a previous build.
echo "BUILD_TIMESTAMP $(date +%s)"
echo "GIT_COMMIT $(git rev-parse HEAD 2>/dev/null || echo 'unknown')"
echo "GIT_BRANCH $(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo 'unknown')"
echo "GIT_DIRTY $(if git diff --quiet 2>/dev/null; then echo 'clean'; else echo 'dirty'; fi)"
```

Make it executable:
```bash
chmod +x workspace_status.sh
```

Add to `.bazelrc`:
```bash
# Configure workspace status script
build --workspace_status_command=./workspace_status.sh
```

### Stamp Attribute Values

| Value | Behavior |
|-------|----------|
| `"auto"` | (default) Defer to global setting. With global default `"auto"`, stamps when `--stamp` is set and templates contain `{{}}` |
| `"force"` | Always stamp if templates contain `{{}}` placeholders, regardless of `--stamp` |
| `"disabled"` | Never use stamp values |

### Derived Stamp Variables

Besides the keys emitted by the workspace status script, rules_img defines one derived
variable:

| Variable | Value |
|----------|-------|
| `BUILD_TIMESTAMP_RFC3339` | Bazel's `BUILD_TIMESTAMP` (unix seconds), formatted as a UTC RFC 3339 timestamp (e.g. `2025-06-15T15:06:40Z`) |

`BUILD_TIMESTAMP` is written by Bazel for every build, so no workspace status script is
required for this. The variable is always defined; it is the empty string when stamping is
inactive, so `{{.BUILD_TIMESTAMP_RFC3339}}` never expands to `<no value>`:

```starlark
image_manifest(
    name = "my_app",
    layers = [":app_layer"],
    annotations = {
        "org.opencontainers.image.created": "{{.BUILD_TIMESTAMP_RFC3339}}",
    },
)
```

To convert any other unix timestamp, use the [`rfc3339`](#rfc3339) function.

### Stamping the Image Config Creation Time

The `created` field of the OCI image config is a trade-off between looking correct and
building reproducibly, so rules_img makes it opt-in.

**Default: no creation time.** rules_img leaves `created` unset. Tools that read the config
render the missing value as the Unix epoch, so `docker inspect` reports
`1970-01-01T00:00:00Z` and `docker images` shows an image that is decades old. That is
confusing, but it is what keeps builds reproducible: the config blob depends only on the
image's actual content, so the same inputs always produce the same config, the same manifest,
and the same image digest. Nothing has to be re-uploaded when you push an image that has not
changed, and remote cache hits stay valid.

**Opt-in: stamp the build time.** `stamp_created = "enabled"` sets `created` to Bazel's build
time, which is the shorthand for `created_timestamp = "{{.BUILD_TIMESTAMP_RFC3339}}"`:

```starlark
# Shorthand: created = Bazel's build time
image_manifest(
    name = "my_app",
    layers = [":app_layer"],
    stamp_created = "enabled",
)

# Equivalent, and open to any template expression
image_manifest(
    name = "my_app_explicit",
    layers = [":app_layer"],
    created_timestamp = "{{.BUILD_TIMESTAMP_RFC3339}}",
)
```

Both require stamping to be active (Bazel's `--stamp`, or `stamp = "force"`); otherwise the
value expands to the empty string and the `created` field stays unset. To opt in for a whole
repository instead of per target, set the global flag in `.bazelrc`:

```bash
build --@rules_img//img/settings:stamp_created=enabled
```

Know what you are buying:

- **The timestamp is best-effort, not exact.** `BUILD_TIMESTAMP` is a volatile workspace
  status value, which Bazel deliberately keeps out of action cache keys. A cached config
  therefore keeps the timestamp of the build that produced it, and only refreshes when the
  action re-executes for some other reason. The `created` value can lag behind the build that
  actually shipped the image.
- **Builds stop being reproducible.** Whenever the action does re-execute, the config blob
  changes, which changes the config digest, the manifest, and the image digest -- even though
  no layer changed.
- **Every changed build costs more work.** A new config and manifest have to be uploaded on
  each push, downstream indexes, signatures, and attestations change with the digest, and any
  consumer keyed on the image digest sees a new image. (Layer blobs are content-addressed and
  unchanged, so they are still deduplicated by the registry.)

For a timestamp from another source (a release date, `SOURCE_DATE_EPOCH`, a `STABLE_` stamp
key), use `created_timestamp` with the appropriate template, or the `created` attribute to
read an RFC 3339 timestamp from a file. A `STABLE_` value is part of the cache key, so it is
accurate whenever it changes -- at the price of rebuilding the image when it does.

### Troubleshooting Stamping

**Stamp variables are empty or not replaced:**
1. Check that `--stamp` is set at Bazel level (or use `stamp = "force"` to bypass)
2. Check that `stamp = "force"` or `--@rules_img//img/settings:stamp=force` is set
3. Verify workspace_status_command is executable and in .bazelrc
4. Test your script: `./workspace_status.sh` should output key-value pairs

**Build not reproducible:**
- Set `--nostamp` and use the default `auto` setting for rules_img stamping
- Use `stamp = "disabled"` if you never want to include stamping information
- Leave `stamp_created` and `created_timestamp` unset (the default), so the image config
  carries no `created` timestamp
- Only enable stamping for release builds using configs

**Testing stamp values:**
```bash
# Check what values are available
bazel build --stamp //:push
cat bazel-bin/push_template.json  # Shows template with stamp placeholders
cat bazel-bin/push.json            # Shows expanded values
```

## Advanced Template Features

### Conditional Logic

```starlark
tag_list = [
    # Use version tag if available, otherwise "dev"
    "{{if .STABLE_CONTAINER_VERSION_TAG}}{{.STABLE_CONTAINER_VERSION_TAG}}{{else}}dev{{end}}",

    # Add suffix only in dev environment
    "latest{{if eq .environment \"dev\"}}-dev{{end}}",

    # Complex conditions
    "{{if and .GIT_COMMIT (ne .GIT_BRANCH \"main\")}}{{.GIT_BRANCH}}-{{.GIT_COMMIT}}{{end}}",
]
```

### Combining Build Settings and Stamping

You can use both build settings and stamp values together:

```starlark
image_push(
    name = "push",
    image = ":my_image",

    # Combine region from build setting with stamp info
    registry = "{{.region}}.registry.example.com",
    repository = "{{.organization}}/{{.STABLE_BUILD_USER}}/myapp",
    tag_list = [
        "{{.environment}}-{{.STABLE_CONTAINER_VERSION_TAG}}",
        "{{.environment}}-{{.GIT_COMMIT}}",
    ],

    build_settings = {
        "environment": ":environment",
        "region": ":region",
        "organization": ":organization",
    },
    stamp = "force",
)
```

## Accessing Base Image Data

The `image_manifest` rule automatically provides access to the base image's configuration and manifest through template variables. This allows you to reference or extend metadata from the base image.

### Available Base Data

When using a `base` image in `image_manifest`, the following template variables are available:

- **`$<ENV>`** - An environment variable from the base image (like `$PATH`).\
  Only variables whose name is made of letters, digits and underscores are exposed.\
  Use `getkv` for the others (e.g. `{{getkv .base.config.config.env "bootstrap.memory_lock"}}`).
- **`.base.config`** - The base image's OCI configuration JSON
- **`.base.manifest`** - The base image's OCI manifest JSON

**Important**: All JSON field names are automatically converted to lowercase for case-insensitive access. For example, if the parent config has `"Architecture": "amd64"`, you access it as `.base.config.architecture`.
If multiple keys normalize to the same name, the exact lowercase key wins. If none is lowercase, the lexicographically first original key wins.

### Common Use Cases

#### Accessing Architecture and OS

```starlark
image_manifest(
    name = "my_image",
    base = "@alpine",
    layers = [":app_layer"],
    labels = {
        "base.architecture": "{{.base.config.architecture}}",  # e.g., "amd64"
        "base.os": "{{.base.config.os}}",                      # e.g., "linux"
    },
)
```

#### Extending Environment Variables from Parent

The parent image's environment variables are stored as an array of `"KEY=VALUE"` strings in `.base.config.config.env`. Use the `getkv`, `appendkv`, or `prependkv` functions to work with them:

```starlark
image_manifest(
    name = "my_image",
    base = "@distroless_base",
    layers = [":app_layer"],
    env = {
        # Extend PATH from parent by appending a custom directory
        # If the base sets $PATH to "/usr/bin:/bin", this results in "/usr/bin:/bin:/opt/bin"
        "PATH": "{{ $PATH }}:/opt/bin",

        # Extend PYTHONPATH from parent by appending a custom directory
        # If the base sets $PYTHONPATH to "/usr/lib/python/site-packages", this results in "/usr/lib/python/site-packages:/custom/site-packages"
        "PYTHONPATH": """{{appendkv .base.config.config.env "PYTHONPATH" ":/custom/site-packages"}}""",

        # Or prepend to LD_LIBRARY_PATH
        # If the base sets $LD_LIBRARY_PATH to "/usr/lib", this results in "/opt/lib:/usr/lib"
        "LD_LIBRARY_PATH": """{{prependkv .base.config.config.env "LD_LIBRARY_PATH" "/opt/lib:"}}""",

        # Access other parent env vars
        "PARENT_HOME": """{{getkv .base.config.config.env "HOME"}}""",
    },
)
```

#### Accessing Parent User

```starlark
image_manifest(
    name = "my_image",
    base = "@alpine",
    layers = [":app_layer"],
    labels = {
        # Note: lowercase field names
        "base.user": "{{.base.config.config.user}}",
    },
)
```

#### Accessing Parent Manifest Metadata

```starlark
image_manifest(
    name = "my_image",
    base = "@alpine",
    layers = [":app_layer"],
    annotations = {
        "parent.digest": "{{.base.manifest.config.digest}}",
        "parent.mediatype": "{{.base.manifest.mediatype}}",
    },
)
```

### Parent Data in image_index

The `image_index` rule also provides access to the first manifest's data through `.base.config` and `.base.manifest`:

```starlark
image_index(
    name = "multiarch",
    manifests = [":image_amd64", ":image_arm64"],
    annotations = {
        # Accesses the first manifest's config
        "reference.architecture": "{{.base.config.architecture}}",
    },
)
```

## Template Functions

In addition to standard Go template features, several custom functions are available to help work with OCI image metadata:

### Key-Value Array Functions

OCI image configurations store environment variables and other settings as arrays of `"KEY=VALUE"` strings. These functions help extract and manipulate such values:

#### `getkv`

Extracts a value from a key-value array.

**Syntax**: `getkv <array> <key>`

```starlark
env = {
    # Extract PATH from parent's env array
    "ORIGINAL_PATH": """{{getkv .base.config.config.env "PATH"}}""",
}
```

**Example**: If the parent has `["PATH=/usr/bin", "HOME=/root"]`, then `getkv .base.config.config.env "PATH"` returns `/usr/bin`.

#### `appendkv`

Extracts a value from a key-value array and appends a suffix.

**Syntax**: `appendkv <array> <key> <suffix>`

```starlark
env = {
    # Extend PATH by appending a custom directory
    "PATH": """{{appendkv .base.config.config.env "PATH" ":/custom/bin"}}""",
}
```

**Example**: If parent has `PATH=/usr/bin`, this returns `/usr/bin:/custom/bin`.

If the key doesn't exist in the array, returns just the suffix.

#### `prependkv`

Extracts a value from a key-value array and prepends a prefix.

**Syntax**: `prependkv <array> <key> <prefix>`

```starlark
env = {
    # Extend LD_LIBRARY_PATH by prepending
    "LD_LIBRARY_PATH": """{{prependkv .base.config.config.env "LD_LIBRARY_PATH" "/opt/lib:"}}""",
}
```

**Example**: If parent has `LD_LIBRARY_PATH=/usr/lib`, this returns `/opt/lib:/usr/lib`.

If the key doesn't exist in the array, returns just the prefix.

### String Manipulation Functions

#### `split`

Splits a string by a separator.

**Syntax**: `split <string> <separator>`

```starlark
# Split PATH into components (returns a slice)
{{range split .path ":"}}{{.}}{{end}}
```

#### `join`

Joins a slice of strings with a separator.

**Syntax**: `join <slice> <separator>`

```starlark
# Join slice with colons
{{join .components ":"}}
```

#### `hasprefix`, `hassuffix`

Check if a string has a given prefix or suffix.

**Syntax**: `hasprefix <string> <prefix>` or `hassuffix <string> <suffix>`

```starlark
{{if hasprefix .path "/usr"}}starts with /usr{{end}}
{{if hassuffix .tag "-dev"}}is a dev tag{{end}}
```

#### `trimprefix`, `trimsuffix`

Remove a prefix or suffix from a string.

**Syntax**: `trimprefix <string> <prefix>` or `trimsuffix <string> <suffix>`

```starlark
# Remove /usr prefix
{{trimprefix .path "/usr"}}

# Remove -dev suffix
{{trimsuffix .tag "-dev"}}
```

### Timestamp Functions

#### `rfc3339`

Converts a unix timestamp (seconds since the epoch) to a UTC RFC 3339 timestamp.

**Syntax**: `rfc3339 <unix timestamp>`

```starlark
annotations = {
    # A stamp value holding unix seconds, as an RFC 3339 timestamp
    "org.opencontainers.image.created": """{{rfc3339 .STABLE_RELEASE_TIMESTAMP}}""",
}
```

**Example**: `1750000000` returns `2025-06-15T15:06:40Z`.

An empty or missing value returns the empty string; a value that is not a unix timestamp
fails the build. `{{.BUILD_TIMESTAMP_RFC3339}}` is the pre-defined equivalent of
`{{rfc3339 .BUILD_TIMESTAMP}}`.
