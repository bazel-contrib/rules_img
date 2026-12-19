package release

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/bazelbuild/rules_go/go/runfiles"
)

// A single-label registry becomes a Docker Hub namespace when joined to a
// repository and reparsed. Check direct joins, not complete user-provided refs.
func TestRegistryReferenceConstruction(t *testing.T) {
	var sources fs.FS = os.DirFS("../../../img_tool")
	if workspace := os.Getenv("TEST_WORKSPACE"); workspace != "" {
		rf, err := runfiles.New()
		if err != nil {
			t.Fatal(err)
		}
		// Support both directory and manifest-based runfiles.
		sources, err = fs.Sub(rf, workspace+"/img_tool")
		if err != nil {
			t.Fatal(err)
		}
	}
	missing := map[string]bool{"cmd/deploy/deploy.go": true, "pkg/push/push.go": true}
	for _, dir := range []string{"cmd", "pkg"} {
		err := fs.WalkDir(sources, dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			data, err := fs.ReadFile(sources, path)
			if err != nil {
				return err
			}
			delete(missing, path)
			for _, pos := range referenceJoins(t, path, data) {
				t.Errorf("%s: pass registry and repository separately to registryopts", pos)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for path := range missing {
		t.Errorf("missing source img_tool/%s", path)
	}
}

func referenceJoins(t *testing.T, path string, src []byte) []token.Position {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	imports := map[string]string{}
	for _, spec := range file.Imports {
		pkg, _ := strconv.Unquote(spec.Path.Value)
		alias := filepath.Base(pkg)
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		imports[alias] = pkg
	}
	fn := func(call *ast.CallExpr, pkg string) string {
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil && imports[id.Name] == pkg {
			return sel.Sel.Name
		}
		return ""
	}
	literal := func(x ast.Expr) string {
		if lit, ok := ast.Unparen(x).(*ast.BasicLit); ok && lit.Kind == token.STRING {
			s, _ := strconv.Unquote(lit.Value)
			return s
		}
		return ""
	}
	var violations []token.Position
	for node := range ast.Preorder(file) {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			continue
		}
		switch fn(call, "github.com/google/go-containerregistry/pkg/name") {
		case "NewRepository", "NewTag", "NewDigest", "ParseReference":
		default:
			continue
		}
		for arg := range ast.Preorder(call.Args[0]) {
			joined := false
			switch x := arg.(type) {
			case *ast.BinaryExpr:
				joined = x.Op == token.ADD && (strings.HasPrefix(literal(x.Y), "/") || literal(x.X) == "/")
			case *ast.CallExpr:
				joined = fn(x, "fmt") == "Sprintf" && len(x.Args) > 1 && strings.HasPrefix(literal(x.Args[0]), "%s/")
			}
			if joined {
				violations = append(violations, fset.Position(call.Pos()))
				break
			}
		}
	}
	return violations
}

func TestReferenceJoinExamples(t *testing.T) {
	src := []byte(`package p
import n "github.com/google/go-containerregistry/pkg/name"
import f "fmt"
func check(host, repo, tag, digest, ref string) {
    n.NewRepository(host + ("/" + repo))
    n.NewTag(f.Sprintf("%s/%s:%s", host, repo, tag))
    n.NewDigest(host + "/" + repo + "@" + digest)
    n.ParseReference(f.Sprintf("%s/%s", host, repo) + ":" + tag)
    n.NewRepository("registry.invalid/" + repo)
    n.NewTag("registry.invalid/validation:" + tag)
    n.ParseReference(ref)
}`)
	if got := referenceJoins(t, "fixture.go", src); len(got) != 4 {
		t.Errorf("expected four joins, got %v", got)
	}
}
