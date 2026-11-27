package updateimages

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// command is a buildozer command and the target it applies to, in the format
// of buildozer's -f files.
type command struct {
	cmd    string
	target string
}

func (c command) String() string { return c.cmd + "|" + c.target }

func setString(attr, value string) string { return fmt.Sprintf("set %s %q", attr, value) }

func setList(attr string, values []string) string {
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		quoted = append(quoted, fmt.Sprintf("%q", value))
	}
	return fmt.Sprintf("set %s [%s]", attr, strings.Join(quoted, ","))
}

// imageRepo is the name of the repository the images extension creates for
// the image with digest.
func imageRepo(digest string) string {
	return "img_" + strings.TrimPrefix(digest, "sha256:")
}

// addCommands works out the buildozer commands that make the changes of the
// results, and records them on the results. Results of entries that can't be
// edited get none.
func addCommands(ws *Workspace, results []*result) []command {
	var all []command
	seen := map[command]bool{}
	emit := func(r *result, c command) {
		if seen[c] {
			return
		}
		seen[c] = true
		all = append(all, c)
		r.Commands = append(r.Commands, c.String())
	}
	// The use_repo edits come first: an image whose imports can't be edited
	// isn't updated at all, nor are the edits that depend on its update.
	useRepos := map[*result][]command{}
	for _, r := range results {
		entry := r.Entry
		// The pulled image changes: by its digest, or by the digest a
		// floating tag resolves to (whose repository is named after that).
		if r.Status != StatusChanged || !entry.InRootFile() || entry.Kind != KindImagesPull || r.movedFrom() == "" || r.movedTo() == "" {
			continue
		}
		commands, err := useRepoCommands(ws, results, r)
		if err != nil {
			r.fail("%v", err)
			continue
		}
		useRepos[r] = commands
	}
	suppressBrokenGroups(results)
	for _, r := range results {
		entry := r.Entry
		if r.Status != StatusChanged || !entry.InRootFile() {
			continue
		}
		target := entry.Target()
		if r.NewDigest != "" {
			emit(r, command{setString("digest", r.NewDigest), target})
		}
		if r.NewTag != "" {
			emit(r, command{setString("tag", r.NewTag), target})
		}
		if r.RemoveUnsafe {
			emit(r, command{"remove unsafe_allow_tag_without_digest", target})
		}
		if r.NewManifest != "" {
			emit(r, command{setString("manifest", r.NewManifest), target})
		}
		if r.SetReferrers != nil {
			if len(*r.SetReferrers) == 0 {
				emit(r, command{"remove referrer_digests", target})
			} else {
				emit(r, command{setList("referrer_digests", *r.SetReferrers), target})
			}
		}
		if len(r.AddReferrers) > 0 {
			emit(r, command{"add referrer_digests " + strings.Join(r.AddReferrers, " "), target})
		}
		for _, c := range useRepos[r] {
			emit(r, c)
		}
	}
	return all
}

// useRepoCommands renames the image repository of an images.pull tag whose
// digest changes in the use_repo calls that import it. It fails if one of them
// imports it through a starred argument, which buildozer can't edit.
func useRepoCommands(ws *Workspace, results []*result, r *result) ([]command, error) {
	entry := r.Entry
	from, to := r.movedFrom(), r.movedTo()
	oldRepo, newRepo := imageRepo(from), imageRepo(to)
	// Another tag of the same extension usage (whose repositories these
	// imports see) may pull the same image and keep doing so: then the
	// repository stays. If they all move, the imports follow, unless they move
	// to different images. A tag of another usage makes a repository of its
	// own.
	for _, other := range ws.Entries {
		if other == entry || other.Kind != KindImagesPull || other.PulledDigest() != from || !sameUsage(entry, other) {
			continue
		}
		var moves *result
		for _, o := range results {
			if o.Entry == other && o.Status == StatusChanged && o.movedTo() != "" {
				moves = o
			}
		}
		switch {
		case moves == nil:
			r.note("%s %s also pulls %s, so the use_repo imports of %s are left as they are", other.Kind, other.DisplayName(), from, oldRepo)
			return nil, nil
		case moves.movedTo() != to:
			return nil, fmt.Errorf("%s %s pulls %s too, but moves to %s instead of %s: change the use_repo imports of %s by hand, to whichever image they should name", other.Kind, other.DisplayName(), from, moves.movedTo(), to, oldRepo)
		}
	}
	var commands []command
	for _, useRepo := range ws.UseRepos {
		if !useRepo.imports(entry.File, entry.proxy, entry.isolated) {
			continue
		}
		if slices.Contains(useRepo.NonLiteral, oldRepo) {
			return nil, fmt.Errorf("the use_repo call at %s:%d imports %s through a variable, which can't be edited automatically; import it as a string, or update the digest and that import by hand", useRepo.File, useRepo.Line, oldRepo)
		}
		if slices.Contains(useRepo.Starred, oldRepo) {
			return nil, fmt.Errorf("the use_repo call at %s:%d imports %s through a starred argument, which can't be edited automatically; import it as %s = %q instead, or update the digest and that import by hand", useRepo.File, useRepo.Line, oldRepo, oldRepo, oldRepo)
		}
		if useRepo.Opaque {
			r.note("the use_repo call at %s:%d has a starred argument that couldn't be evaluated; if it imports %s, change that to %s by hand", useRepo.File, useRepo.Line, oldRepo, newRepo)
		}
		keywords := make([]string, 0, len(useRepo.Keywords))
		for keyword := range useRepo.Keywords {
			keywords = append(keywords, keyword)
		}
		sort.Strings(keywords)
		for _, keyword := range keywords {
			if useRepo.Keywords[keyword] == oldRepo {
				commands = append(commands, command{setString(keyword, newRepo), useRepo.Target()})
			}
		}
		for _, repo := range useRepo.Positional {
			if repo == oldRepo {
				// The import becomes a mapping from the old name, so that
				// labels like @img_<old>//:image keep working. use_repo_remove
				// goes by the extension's name, so it removes the positional
				// import and not the mapping, whose value is the new name.
				commands = append(commands,
					command{setString(oldRepo, newRepo), useRepo.Target()},
					command{fmt.Sprintf("use_repo_remove %s %s", useRepo.Proxy, oldRepo), "//" + useRepo.File + ":all"},
				)
			}
		}
	}
	return commands, nil
}

// sameUsage tells whether two images.pull tags are of the same extension
// usage: the proxy of one file, or (unless isolated) any of the root module.
func sameUsage(a, b *Entry) bool {
	if a.isolated || b.isolated {
		return a.File == b.File && a.proxy == b.proxy
	}
	return true
}

// runBuildozer applies the commands with the buildozer binary.
func runBuildozer(buildozer, workspace string, commands []command) error {
	path, err := exec.LookPath(buildozer)
	if err != nil {
		return fmt.Errorf("buildozer is needed to apply the changes, but %q was not found (install it, pass --buildozer, or use --mode=commands to print the commands instead): %w", buildozer, err)
	}
	// It runs in the workspace: a relative path must still name the binary
	// it named here. And buildozer resolves a relative -root_dir from where it
	// runs, which would apply the path twice.
	if path, err = filepath.Abs(path); err != nil {
		return err
	}
	if workspace, err = filepath.Abs(workspace); err != nil {
		return err
	}
	var script bytes.Buffer
	for _, c := range commands {
		fmt.Fprintln(&script, c)
	}
	file, err := os.CreateTemp("", "update-images-*.buildozer")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(script.Bytes()); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	// Buildozer writes file by file: if it fails on one, the others are
	// restored, so that the edits that depend on each other (a digest and the
	// images.referrers tag that follows it) are made together or not at all.
	saved, err := snapshot(workspace, commands)
	if err != nil {
		return err
	}
	cmd := exec.Command(path, "-root_dir", workspace, "-f", file.Name())
	cmd.Dir = workspace
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 3 {
		// Buildozer's exit code when there was nothing to change.
		return nil
	}
	if err != nil {
		err = fmt.Errorf("running %s -f %s in %s: %w", filepath.Base(path), file.Name(), workspace, err)
		if restoreErr := saved.restore(); restoreErr != nil {
			return errors.Join(err, fmt.Errorf("restoring the files it may have changed: %w", restoreErr))
		}
		return fmt.Errorf("%w (no file was changed)", err)
	}
	return nil
}

// fileSnapshot is the contents of files, by path.
type fileSnapshot map[string][]byte

// snapshot saves the files that the commands edit.
func snapshot(workspace string, commands []command) (fileSnapshot, error) {
	saved := fileSnapshot{}
	for _, c := range commands {
		rel, _, ok := strings.Cut(strings.TrimPrefix(c.target, "//"), ":")
		if !ok {
			continue
		}
		path := filepath.Join(workspace, filepath.FromSlash(rel))
		if _, done := saved[path]; done {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		saved[path] = data
	}
	return saved, nil
}

func (s fileSnapshot) restore() error {
	var errs []error
	for path, data := range s {
		current, err := os.ReadFile(path)
		if err == nil && bytes.Equal(current, data) {
			continue
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
