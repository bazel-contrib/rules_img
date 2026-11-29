module github.com/bazel-contrib/rules_img/modules/rules_img_internal_tools

go 1.26.5

toolchain go1.27.4

require (
	github.com/bazel-contrib/rules_img/img_tool v0.3.23
	github.com/bazelbuild/bazel-gazelle v0.54.0
	github.com/bazelbuild/buildtools v0.0.0-20260904073137-eaa4d125b423
	github.com/bazelbuild/rules_go v0.65.0
	github.com/google/go-containerregistry v0.22.1
	github.com/klauspost/compress v1.20.3
)

require (
	github.com/bazel-contrib/bazel-gazelle/v2 v2.0.0-beta.2 // indirect
	github.com/bmatcuk/doublestar/v4 v4.10.3 // indirect
	golang.org/x/mod v0.42.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/tools/go/vcs v0.1.0-deprecated // indirect
)
