package updateimages

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/modulefile"
)

// Kind is the kind of call that declares an image.
type Kind string

const (
	// KindPull is a call of the pull repository rule, via use_repo_rule.
	KindPull Kind = "pull"
	// KindImagesPull is an images.pull tag of the images module extension.
	KindImagesPull Kind = "images.pull"
	// KindImagesReferrers is an images.referrers tag of the images module
	// extension, which attaches referrers to a manifest pulled by any module.
	KindImagesReferrers Kind = "images.referrers"
)

const defaultRegistry = "index.docker.io"

// Entry is one image declaration (or images.referrers tag).
type Entry struct {
	Kind Kind `json:"kind"`
	// Module and Version identify the module that declares the entry. They are
	// empty for entries of the root module that were found by parsing its files.
	Module  string `json:"module,omitempty"`
	Version string `json:"version,omitempty"`
	// Root tells whether the root module declares the entry. Only those can be
	// edited.
	Root bool `json:"root"`
	// File (relative to the workspace root) and Line locate the call.
	File string `json:"file,omitempty"`
	Line int    `json:"line,omitempty"`

	Name       string   `json:"name,omitempty"`
	Registry   string   `json:"registry,omitempty"`
	Registries []string `json:"registries,omitempty"`
	Repository string   `json:"repository,omitempty"`
	Tag        string   `json:"tag,omitempty"`
	Digest     string   `json:"digest,omitempty"`
	// ResolvedDigest is what the images extension resolved the tag of a pull
	// without a digest to (unsafe_allow_tag_without_digest), if known.
	ResolvedDigest              string   `json:"resolved_digest,omitempty"`
	Manifest                    string   `json:"manifest,omitempty"`
	ReferrerDigests             []string `json:"referrer_digests,omitempty"`
	ReferrerArtifactTypes       []string `json:"referrer_artifact_types,omitempty"`
	ReferrerCosignTags          []string `json:"referrer_cosign_tags,omitempty"`
	ReferrerBuildKit            bool     `json:"referrer_buildkit_attestations,omitempty"`
	HasReferrerArtifacts        bool     `json:"has_referrer_artifacts,omitempty"`
	Platforms                   []string `json:"platforms,omitempty"`
	LayerHandling               string   `json:"layer_handling,omitempty"`
	UnsafeAllowTagWithoutDigest bool     `json:"unsafe_allow_tag_without_digest,omitempty"`
	DevDependency               bool     `json:"dev_dependency,omitempty"`

	// proxy is the name of the extension proxy the tag was called on, and
	// isolated whether its extension usage is isolated.
	proxy    string
	isolated bool
	// present and literal record which attributes are set, and which of them
	// are written out as literals (so they can be rewritten in place).
	present map[string]bool
	literal map[string]bool
	// unresolved are the attributes whose value could not be evaluated.
	unresolved []string
}

// DisplayName is the name the entry is referred to by: its name, its
// repository, or (for images.referrers) its manifest.
func (e *Entry) DisplayName() string {
	switch {
	case e.Name != "":
		return e.Name
	case e.Repository != "":
		return e.Repository
	}
	return e.Manifest
}

// PulledDigest is the digest of the image the entry pulls: its digest, or what
// the extension resolved its tag to.
func (e *Entry) PulledDigest() string {
	if e.Digest != "" {
		return e.Digest
	}
	return e.ResolvedDigest
}

// Where says where the entry is declared.
func (e *Entry) Where() string {
	if e.File != "" {
		return fmt.Sprintf("%s:%d", e.File, e.Line)
	}
	if e.Version != "" {
		return e.Module + "@" + e.Version
	}
	return e.Module
}

// Target is the buildozer target of the call.
func (e *Entry) Target() string {
	return fmt.Sprintf("//%s:%%%d", e.File, e.Line)
}

// Editable tells whether attribute attr can be set in place: the entry is in
// a MODULE.bazel file of the root module and the attribute is either unset or
// a literal.
func (e *Entry) Editable(attr string) bool {
	return e.InRootFile() && (!e.present[attr] || e.literal[attr])
}

// InRootFile tells whether the entry is in a MODULE.bazel file of the root
// module, where its changes can be made: the edits of other entries are only
// proposals.
func (e *Entry) InRootFile() bool {
	return e.Root && e.File != ""
}

// sourcesKnown fails if where the image is pulled from couldn't be
// evaluated: a digest or tag resolved elsewhere (the default registry, say)
// must not be written.
func (e *Entry) sourcesKnown() error {
	for _, attr := range []string{"registry", "registries", "repository"} {
		if slices.Contains(e.unresolved, attr) {
			return fmt.Errorf("%s couldn't be evaluated, so where the image is pulled from isn't known; edit it by hand", attr)
		}
	}
	return nil
}

// Sources are the places to pull the image from, in the order they are tried.
func (e *Entry) Sources() []source {
	var registries []string
	if e.Registry != "" {
		registries = append(registries, e.Registry)
	}
	registries = append(registries, e.Registries...)
	if len(registries) == 0 {
		registries = []string{defaultRegistry}
	}
	sources := make([]source, 0, len(registries))
	for _, registry := range registries {
		sources = append(sources, source{Registry: registry, Repository: e.Repository})
	}
	return sources
}

// Ref is a human readable reference: the first source, tag and digest.
func (e *Entry) Ref() string {
	if e.Kind == KindImagesReferrers {
		return "@" + e.Manifest
	}
	ref := e.Sources()[0].String()
	if e.Tag != "" {
		ref += ":" + e.Tag
	}
	if e.Digest != "" {
		ref += "@" + e.Digest
	}
	return ref
}

// source is a registry and a repository on it.
type source struct {
	Registry   string `json:"registry"`
	Repository string `json:"repository"`
}

func (s source) String() string { return s.Registry + "/" + s.Repository }

// UseRepo is a use_repo call.
type UseRepo struct {
	File       string
	Line       int
	Proxy      string
	Positional []string
	// Keywords maps the apparent names of imported repositories to their
	// names in the extension.
	Keywords map[string]string
	// Starred are the names in the extension of the repositories imported
	// through *list or **dict arguments, and NonLiteral those imported through
	// a positional argument that isn't a string literal (a variable): buildozer
	// can't edit either.
	Starred, NonLiteral []string
	// Opaque tells whether a starred argument couldn't be evaluated, so the
	// call may import more than is known.
	Opaque bool

	// images tells whether the proxy is one of the images extension, and
	// isolated whether its usage is isolated.
	images, isolated bool
}

// imports tells whether the use_repo call imports the repositories that the
// images.pull tags on proxy (in file, isolated or not) make: those of its
// proxy, or, for a usage that isn't isolated, those of every non-isolated
// usage of the extension in the root module, whichever file it is in.
func (u *UseRepo) imports(file, proxy string, isolated bool) bool {
	if u.File == file && u.Proxy == proxy {
		return true
	}
	return u.images && !u.isolated && !isolated
}

// Target is the buildozer target of the use_repo call.
func (u *UseRepo) Target() string {
	return fmt.Sprintf("//%s:%%%d", u.File, u.Line)
}

// Settings are the attributes of the root module's images.settings tag that
// affect registry access.
type Settings struct {
	CredentialHelper string
	DockerConfigPath string
	// Config is the path of the file that the config attribute labels,
	// relative to the workspace root.
	Config string
}

// Workspace is what was found in the MODULE.bazel files of the root module.
type Workspace struct {
	Root     string
	Files    []string
	Entries  []*Entry
	UseRepos []*UseRepo
	Settings Settings
	// Warnings are about what was found but can't be used.
	Warnings []string
}

type settingsTag struct {
	file     string
	line     int
	settings Settings
}

type parsedFile struct {
	rel  string
	file *modulefile.File
}

type scanner struct {
	root  string
	files []parsedFile
	seen  map[string]bool
	// includes maps a file and the line of an include() in it to the
	// included file.
	includes map[string]map[int]string
	// settings are the images.settings tags, where they are.
	settings []settingsTag
	// moduleName is the name of the root module; rulesImgRepos are the
	// apparent names under which it sees rules_img.
	moduleName     string
	moduleRepoName string
	rulesImgRepos  map[string]bool
}

// ScanWorkspace parses the MODULE.bazel file of the workspace at root, and
// every file it includes, and returns the images they declare.
func ScanWorkspace(root string) (*Workspace, error) {
	s := &scanner{root: root, seen: map[string]bool{}, includes: map[string]map[int]string{}, rulesImgRepos: map[string]bool{"rules_img": true}}
	if err := s.parse("MODULE.bazel"); err != nil {
		return nil, err
	}
	// Repository names are module-wide, so collect them from every file before
	// resolving any label.
	for _, f := range s.files {
		for _, stmt := range f.file.Stmts {
			call := stmtCall(stmt)
			if call == nil {
				continue
			}
			switch calleeName(call) {
			case "module":
				s.moduleName, _ = modulefile.AsString(modulefile.Eval(call.Keyword("name"), nil))
				s.moduleRepoName, _ = modulefile.AsString(modulefile.Eval(call.Keyword("repo_name"), nil))
			case "bazel_dep":
				name, _ := modulefile.AsString(modulefile.Eval(call.Keyword("name"), nil))
				if name != "rules_img" {
					continue
				}
				if repoName, ok := modulefile.AsString(modulefile.Eval(call.Keyword("repo_name"), nil)); ok && repoName != "" {
					delete(s.rulesImgRepos, "rules_img")
					s.rulesImgRepos[repoName] = true
				}
			}
		}
	}
	ws := &Workspace{Root: root}
	for _, f := range s.files {
		ws.Files = append(ws.Files, f.rel)
		s.collect(f, ws)
	}
	ws.Settings = s.lastSettings()
	return ws, nil
}

// lastSettings returns the images.settings tag that Bazel evaluates last: the
// statements of an included file run where it is included.
func (s *scanner) lastSettings() Settings {
	files := map[string]*modulefile.File{}
	for _, f := range s.files {
		files[f.rel] = f.file
	}
	order := map[string]int{}
	seq := 0
	walked := map[string]bool{}
	var walk func(rel string)
	walk = func(rel string) {
		if walked[rel] || files[rel] == nil {
			return
		}
		walked[rel] = true
		for _, stmt := range files[rel].Stmts {
			call := stmtCall(stmt)
			if call == nil {
				continue
			}
			line := call.Start().Line
			if included, ok := s.includes[rel][line]; ok {
				walk(included)
				continue
			}
			seq++
			order[fmt.Sprintf("%s:%d", rel, line)] = seq
		}
	}
	walk("MODULE.bazel")
	var last Settings
	best := -1
	for _, tag := range s.settings {
		if n := order[fmt.Sprintf("%s:%d", tag.file, tag.line)]; n > best {
			best, last = n, tag.settings
		}
	}
	return last
}

func (s *scanner) parse(rel string) error {
	if s.seen[rel] {
		return nil
	}
	s.seen[rel] = true
	data, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("reading %s: %w", rel, err)
	}
	file, err := modulefile.Parse(rel, data)
	if err != nil {
		return err
	}
	s.files = append(s.files, parsedFile{rel: rel, file: file})
	env := modulefile.Env{}
	for _, stmt := range file.Stmts {
		if assign, ok := stmt.(*modulefile.Assign); ok {
			assign.Bind(env)
			continue
		}
		if exprStmt, ok := stmt.(*modulefile.ExprStmt); ok {
			exprStmt.Bind(env)
		}
		call := stmtCall(stmt)
		if call == nil || calleeName(call) != "include" {
			continue
		}
		positional := call.Positional()
		if len(positional) != 1 {
			return fmt.Errorf("%s:%d: include() takes exactly one label", rel, call.Start().Line)
		}
		label, ok := modulefile.AsString(modulefile.Eval(positional[0], env))
		if !ok {
			return fmt.Errorf("%s:%d: can't evaluate the label passed to include()", rel, call.Start().Line)
		}
		included, err := s.includePath(rel, label)
		if err != nil {
			return fmt.Errorf("%s:%d: %w", rel, call.Start().Line, err)
		}
		if s.includes[rel] == nil {
			s.includes[rel] = map[int]string{}
		}
		s.includes[rel][call.Start().Line] = included
		if err := s.parse(included); err != nil {
			return err
		}
	}
	return nil
}

// includePath resolves the label of an included file to a path relative to
// the workspace root. Included files are always in the main repository.
func (s *scanner) includePath(from, label string) (string, error) {
	pkg, name, ok := strings.Cut(label, ":")
	if !ok {
		// //pkg is short for //pkg:pkg (the last component of the package).
		if !strings.Contains(label, "//") || strings.HasSuffix(label, "//") {
			return "", fmt.Errorf("include(%q): label has no target name", label)
		}
		pkg = label
		name = label[strings.LastIndex(label, "/")+1:]
	}
	switch {
	case pkg == "":
		// A label relative to the package of the including file.
		pkg = filepath.ToSlash(filepath.Dir(from))
		if pkg == "." {
			pkg = ""
		}
	case strings.HasPrefix(pkg, "//"):
		pkg = strings.TrimPrefix(pkg, "//")
	case strings.HasPrefix(pkg, "@"):
		repo, rest, ok := strings.Cut(strings.TrimLeft(pkg, "@"), "//")
		if !ok || (repo != "" && repo != s.moduleName && repo != s.moduleRepoName) {
			return "", fmt.Errorf("include(%q): can only include files of the main repository", label)
		}
		pkg = rest
	default:
		return "", fmt.Errorf("include(%q): invalid label", label)
	}
	if pkg == "" {
		return name, nil
	}
	return pkg + "/" + name, nil
}

// isRulesImgLabel tells whether label names the file at path (like
// "//img:extensions.bzl") of rules_img.
func (s *scanner) isRulesImgLabel(label, path string) bool {
	repo := ""
	rest := label
	canonical := strings.HasPrefix(label, "@@")
	if strings.HasPrefix(label, "@") {
		var ok bool
		repo, rest, ok = strings.Cut(strings.TrimLeft(label, "@"), "//")
		if !ok {
			return false
		}
		rest = "//" + rest
	}
	if rest != path {
		return false
	}
	if repo == "" {
		// The main repository.
		return s.moduleName == "rules_img"
	}
	if canonical {
		return repo == "rules_img+" || repo == "rules_img~" || repo == "rules_img"
	}
	if s.moduleName == "rules_img" && (repo == s.moduleName || repo == s.moduleRepoName) {
		return true
	}
	return s.rulesImgRepos[repo]
}

type proxyKind int

const (
	proxyImages proxyKind = iota + 1
	proxyPull
)

type proxy struct {
	kind proxyKind
	dev  bool
	// isolate tells whether the extension usage is isolated (its repositories
	// are its own, not those of the module's other usages).
	isolate bool
}

func (s *scanner) collect(f parsedFile, ws *Workspace) {
	env := modulefile.Env{}
	proxies := map[string]proxy{}
	for _, stmt := range f.file.Stmts {
		if assign, ok := stmt.(*modulefile.Assign); ok {
			if name, ok := assign.Name(); ok && assign.Op == "=" {
				var p proxy
				found := false
				switch value := assign.Value.(type) {
				case *modulefile.Call:
					p, found = s.proxyOf(value, env)
				case *modulefile.Ident:
					// Another name for a proxy: alias = images.
					p, found = proxies[value.Name]
				}
				if found {
					proxies[name] = p
					env[name] = modulefile.Unknown{}
					continue
				}
			}
			for _, name := range assign.Names() {
				delete(proxies, name)
			}
			assign.Bind(env)
			continue
		}
		if exprStmt, ok := stmt.(*modulefile.ExprStmt); ok {
			exprStmt.Bind(env)
		}
		call := stmtCall(stmt)
		if call == nil {
			continue
		}
		line := call.Start().Line
		switch fn := call.Fn.(type) {
		case *modulefile.Ident:
			if fn.Name == "use_repo" {
				if useRepo := useRepoOf(f.rel, call, env); useRepo != nil {
					if p, ok := proxies[useRepo.Proxy]; ok && p.kind == proxyImages {
						useRepo.images, useRepo.isolated = true, p.isolate
					}
					ws.UseRepos = append(ws.UseRepos, useRepo)
				}
				continue
			}
			p, ok := proxies[fn.Name]
			if !ok || p.kind != proxyPull {
				continue
			}
			entry := newEntry(KindPull, f.rel, line, call, env)
			if dev, ok := modulefile.AsBool(modulefile.Eval(call.Keyword("dev_dependency"), env)); ok {
				entry.DevDependency = dev
			}
			ws.Entries = append(ws.Entries, entry)
		case *modulefile.Dot:
			ident, ok := fn.X.(*modulefile.Ident)
			if !ok {
				continue
			}
			p, ok := proxies[ident.Name]
			if !ok || p.kind != proxyImages {
				continue
			}
			switch fn.Name {
			case "pull":
				entry := newEntry(KindImagesPull, f.rel, line, call, env)
				entry.proxy = ident.Name
				entry.isolated = p.isolate
				entry.DevDependency = p.dev
				ws.Entries = append(ws.Entries, entry)
			case "referrers":
				entry := newEntry(KindImagesReferrers, f.rel, line, call, env)
				entry.proxy = ident.Name
				entry.DevDependency = p.dev
				ws.Entries = append(ws.Entries, entry)
			case "settings":
				// The last tag wins as a whole, as in the extension: an
				// attribute it leaves out is unset, whatever an earlier tag said.
				var settings Settings
				settings.CredentialHelper, _ = modulefile.AsString(modulefile.Eval(call.Keyword("credential_helper"), env))
				settings.DockerConfigPath, _ = modulefile.AsString(modulefile.Eval(call.Keyword("docker_config_path"), env))
				if label, ok := modulefile.AsString(modulefile.Eval(call.Keyword("config"), env)); ok && label != "" {
					if path, err := s.includePath(f.rel, label); err == nil {
						settings.Config = path
					} else {
						ws.Warnings = append(ws.Warnings, fmt.Sprintf("%s:%d: the config of images.settings isn't used, so registries are accessed with the credentials found otherwise: %v", f.rel, line, err))
					}
				}
				s.settings = append(s.settings, settingsTag{file: f.rel, line: line, settings: settings})
			}
		}
	}
}

// proxyOf tells whether call creates a proxy for the images extension or the
// pull repository rule of rules_img.
func (s *scanner) proxyOf(call *modulefile.Call, env modulefile.Env) (proxy, bool) {
	name := calleeName(call)
	if name != "use_extension" && name != "use_repo_rule" {
		return proxy{}, false
	}
	positional := call.Positional()
	if len(positional) != 2 {
		return proxy{}, false
	}
	label, ok1 := modulefile.AsString(modulefile.Eval(positional[0], env))
	symbol, ok2 := modulefile.AsString(modulefile.Eval(positional[1], env))
	if !ok1 || !ok2 {
		return proxy{}, false
	}
	dev, _ := modulefile.AsBool(modulefile.Eval(call.Keyword("dev_dependency"), env))
	isolate, _ := modulefile.AsBool(modulefile.Eval(call.Keyword("isolate"), env))
	switch {
	case name == "use_extension" && symbol == "images" && s.isRulesImgLabel(label, "//img:extensions.bzl"):
		return proxy{kind: proxyImages, dev: dev, isolate: isolate}, true
	case name == "use_repo_rule" && symbol == "pull" && s.isRulesImgLabel(label, "//img:pull.bzl"):
		return proxy{kind: proxyPull, dev: dev}, true
	}
	return proxy{}, false
}

func newEntry(kind Kind, file string, line int, call *modulefile.Call, env modulefile.Env) *Entry {
	entry := &Entry{
		Kind:    kind,
		Root:    true,
		File:    file,
		Line:    line,
		present: map[string]bool{},
		literal: map[string]bool{},
	}
	str := func(attr string, dst *string) {
		x := call.Keyword(attr)
		if x == nil {
			return
		}
		entry.present[attr] = true
		entry.literal[attr] = modulefile.IsLiteral(x)
		value, ok := modulefile.AsString(modulefile.Eval(x, env))
		if !ok {
			entry.unresolved = append(entry.unresolved, attr)
			return
		}
		*dst = value
	}
	strs := func(attr string, dst *[]string) {
		x := call.Keyword(attr)
		if x == nil {
			return
		}
		entry.present[attr] = true
		entry.literal[attr] = modulefile.IsLiteral(x)
		value, ok := modulefile.AsStrings(modulefile.Eval(x, env))
		if !ok {
			entry.unresolved = append(entry.unresolved, attr)
			return
		}
		*dst = value
	}
	str("name", &entry.Name)
	str("registry", &entry.Registry)
	strs("registries", &entry.Registries)
	str("repository", &entry.Repository)
	str("tag", &entry.Tag)
	str("digest", &entry.Digest)
	str("manifest", &entry.Manifest)
	strs("referrer_digests", &entry.ReferrerDigests)
	strs("referrer_artifact_types", &entry.ReferrerArtifactTypes)
	strs("referrer_cosign_tags", &entry.ReferrerCosignTags)
	strs("platforms", &entry.Platforms)
	str("layer_handling", &entry.LayerHandling)
	if x := call.Keyword("referrer_artifacts"); x != nil {
		entry.present["referrer_artifacts"] = true
		entry.HasReferrerArtifacts = true
	}
	if x := call.Keyword("referrer_buildkit_attestations"); x != nil {
		entry.present["referrer_buildkit_attestations"] = true
		entry.literal["referrer_buildkit_attestations"] = modulefile.IsLiteral(x)
		value, ok := modulefile.AsBool(modulefile.Eval(x, env))
		if !ok {
			entry.unresolved = append(entry.unresolved, "referrer_buildkit_attestations")
		}
		entry.ReferrerBuildKit = value
	}
	if x := call.Keyword("unsafe_allow_tag_without_digest"); x != nil {
		entry.present["unsafe_allow_tag_without_digest"] = true
		entry.literal["unsafe_allow_tag_without_digest"] = modulefile.IsLiteral(x)
		value, ok := modulefile.AsBool(modulefile.Eval(x, env))
		if !ok {
			entry.unresolved = append(entry.unresolved, "unsafe_allow_tag_without_digest")
		}
		entry.UnsafeAllowTagWithoutDigest = value
	}
	// Attributes passed through **kwargs are set, but can't be edited in
	// place (another keyword next to them would be a duplicate): those of a
	// dict that can't be evaluated may be any.
	for _, arg := range call.Args {
		if arg.Star != 2 {
			continue
		}
		var keys []string
		if dict, ok := modulefile.Eval(arg.Value, env).(*modulefile.DictValue); ok {
			for _, key := range dict.Keys {
				if name, ok := modulefile.AsString(key); ok {
					keys = append(keys, name)
				} else {
					keys = append(keys, editableAttrs...)
				}
			}
		} else {
			keys = editableAttrs
		}
		for _, key := range keys {
			entry.present[key] = true
			entry.literal[key] = false
			if !slices.Contains(entry.unresolved, key) {
				entry.unresolved = append(entry.unresolved, key)
			}
		}
	}
	sort.Strings(entry.unresolved)
	return entry
}

// editableAttrs are the attributes the commands may set, or read to decide
// where to pull from.
var editableAttrs = []string{"digest", "tag", "manifest", "referrer_digests", "unsafe_allow_tag_without_digest", "registry", "registries", "repository"}

func useRepoOf(file string, call *modulefile.Call, env modulefile.Env) *UseRepo {
	positional := call.Positional()
	if len(positional) == 0 {
		return nil
	}
	ident, ok := positional[0].(*modulefile.Ident)
	if !ok {
		return nil
	}
	useRepo := &UseRepo{File: file, Line: call.Start().Line, Proxy: ident.Name, Keywords: map[string]string{}}
	for _, x := range positional[1:] {
		if repo, ok := modulefile.AsString(modulefile.Eval(x, env)); ok {
			if modulefile.IsLiteral(x) {
				useRepo.Positional = append(useRepo.Positional, repo)
			} else {
				useRepo.NonLiteral = append(useRepo.NonLiteral, repo)
			}
		}
	}
	for _, arg := range call.Args {
		if arg.Star != 0 {
			switch value := modulefile.Eval(arg.Value, env).(type) {
			case *modulefile.DictValue:
				for _, v := range value.Values {
					if repo, ok := modulefile.AsString(v); ok {
						useRepo.Starred = append(useRepo.Starred, repo)
					} else {
						useRepo.Opaque = true
					}
				}
			default:
				if repos, ok := modulefile.AsStrings(value); ok {
					useRepo.Starred = append(useRepo.Starred, repos...)
				} else {
					useRepo.Opaque = true
				}
			}
			continue
		}
		if arg.Name == "" {
			continue
		}
		if repo, ok := modulefile.AsString(modulefile.Eval(arg.Value, env)); ok {
			useRepo.Keywords[arg.Name] = repo
		}
	}
	return useRepo
}

func stmtCall(stmt modulefile.Stmt) *modulefile.Call {
	if exprStmt, ok := stmt.(*modulefile.ExprStmt); ok {
		call, _ := exprStmt.X.(*modulefile.Call)
		return call
	}
	return nil
}

func calleeName(call *modulefile.Call) string {
	if ident, ok := call.Fn.(*modulefile.Ident); ok {
		return ident.Name
	}
	return ""
}
