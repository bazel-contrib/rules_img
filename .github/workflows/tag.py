"""Validate a manual release selection and tag the checked-out main commit."""

import ast
import json
import os
import re
import subprocess
from pathlib import Path


MODULES = (
    "rules_img",
    "rules_img_sbom",
    "rules_img_signer_cosign",
    "rules_img_signer_notation",
)
VERSION = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+(?:-[a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)*)?")


def version(path, name, function="module"):
    # Read only literal arguments of the named top-level call. In particular,
    # never fall back to a bazel_dep version or execute the Starlark file.
    tree = ast.parse(path.read_text(), filename=str(path))
    matches = []
    for stmt in tree.body:
        if not isinstance(stmt, ast.Expr) or not isinstance(stmt.value, ast.Call):
            continue
        call = stmt.value
        if not isinstance(call.func, ast.Name) or call.func.id != function:
            continue
        args = {kw.arg: kw.value.value for kw in call.keywords if isinstance(kw.value, ast.Constant)}
        if args.get("name") == name:
            matches.append(args.get("version"))
    number = matches[0] if len(matches) == 1 else None
    if not isinstance(number, str) or not VERSION.fullmatch(number):
        raise SystemExit(f"Expected one valid version for {name} in {path}")
    return number


def release_tag(module):
    if module == "rules_img":
        number = version(Path("MODULE.bazel"), module)
        if version(Path("img_tool/MODULE.bazel"), "rules_img_tool") != number:
            raise SystemExit("rules_img and rules_img_tool versions differ")
        return f"v{number}"

    number = version(Path("modules") / module / "MODULE.bazel", module)
    # The release bundle uses a separate version target for its archive name.
    target = module.removeprefix("rules_img_") + "_version"
    if version(Path("img/private/release/BUILD.bazel"), target, "version") != number:
        raise SystemExit(f"{module} version does not match //img/private/release:{target}")
    return f"{module}-v{number}"


def check_available(tags, sha):
    # The main pipeline also creates the corresponding Go module tag.
    expected = set(tags.values())
    if "rules_img" in tags:
        expected.add("img_tool/" + tags["rules_img"])

    tag_refs = [f"refs/tags/{tag}" for tag in expected]
    # Listing releases also catches drafts without tags. Fail closed on API errors.
    releases = subprocess.check_output(
        ["gh", "api", "--paginate", "repos/{owner}/{repo}/releases?per_page=100", "--jq", ".[].tag_name"],
        text=True,
    ).splitlines()
    refs = subprocess.check_output(
        ["git", "ls-remote", "--refs", "origin", "refs/heads/main", *tag_refs], text=True
    )
    remote = {ref: commit for commit, ref in (line.split() for line in refs.splitlines())}
    if remote.get("refs/heads/main") != sha:
        raise SystemExit("main has moved. Start a new run from the current main branch.")
    for tag in sorted(expected):
        if f"refs/tags/{tag}" in remote or tag in releases:
            raise SystemExit(f"A tag or release already exists for {tag}")


def bcr_author_args():
    # Capture the operator before GITHUB_TOKEN dispatches the release as a bot.
    # Without a human actor, publish.yaml supplies the default BCR author.
    actor = os.environ.get("GITHUB_ACTOR")
    actor_id = os.environ.get("GITHUB_ACTOR_ID")
    if not actor or not actor_id or actor.endswith("[bot]"):
        return []
    return [
        "-f", f"author_name={actor}",
        "-f", f"author_email={actor_id}+{actor}@users.noreply.github.com",
    ]


def main():
    selected = json.loads(os.environ["COMPONENTS"])
    tags = {module: release_tag(module) for module in MODULES if selected.get(module) is True}
    if not tags:
        raise SystemExit("Select at least one component to release")

    sha = os.environ["GITHUB_SHA"]
    check_available(tags, sha)
    # Push the entire selection or none of it. Never move an existing tag.
    refspecs = [f"{sha}:refs/tags/{tag}" for tag in tags.values()]
    subprocess.run(["git", "push", "--atomic", "origin", *refspecs], check=True)

    # GITHUB_TOKEN pushes do not trigger push workflows. Dispatch each workflow
    # at its tag so it has the same source, ref and provenance as a manual push.
    failed = []
    for module, tag in tags.items():
        if module == "rules_img":
            workflows = ("release.yaml", "push_services.yaml")
        else:
            workflows = ("release_module.yaml",)
        for workflow in workflows:
            command = ["gh", "workflow", "run", workflow, "--ref", tag]
            if workflow != "push_services.yaml":
                command.extend(bcr_author_args())
            print(f"Dispatching {workflow} at {tag}", flush=True)
            if subprocess.run(command).returncode:
                failed.append(" ".join(command))
    if failed:
        raise SystemExit("Tags pushed. Retry failed dispatches with:\n" + "\n".join(failed))


if __name__ == "__main__":
    main()
