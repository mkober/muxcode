package harness

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// socketBindFuncs are the package-level calls that bind a socket, by import
// path. Matched on the import's local name, so an alias (ht "…/httptest")
// does not slip past, and for a dot import (. "net") on the bare name. A copy
// of the bus module's guard (MUX-238) — the
// modules share no code.
var socketBindFuncs = map[string]map[string]bool{
	"net/http/httptest": {"NewServer": true, "NewTLSServer": true, "NewUnstartedServer": true},
	"net": {"Listen": true, "ListenTCP": true, "ListenUDP": true, "ListenUnix": true, "ListenUnixgram": true,
		"ListenPacket": true, "ListenIP": true, "ListenMulticastUDP": true},
	"net/http": {"ListenAndServe": true, "ListenAndServeTLS": true},
}

// socketBindMethods bind when called on a value — net.ListenConfig's Listen
// and ListenPacket, http.Server's ListenAndServe(TLS). Without type information
// any receiver is flagged; no test calls a method of these names otherwise.
var socketBindMethods = map[string]bool{"Listen": true, "ListenPacket": true, "ListenAndServe": true, "ListenAndServeTLS": true}

// socketBindingSites returns "<file>:<line>: <call>" for every socket-binding
// call in the *_test.go files under root, except the allowed paths (relative to
// root, slash-separated), and how many test files it read, in walk order
// (lexical by path) and each file's sites in source order. It reads the AST,
// not text, so the names above, held in string literals here, and a helper's
// comments naming them never match.
func socketBindingSites(t *testing.T, root string, allowed map[string]bool) ([]string, int) {
	t.Helper()
	var sites []string
	scanned := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (d.Name() == "testdata" || d.Name() == "vendor" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if !strings.HasSuffix(path, "_test.go") || allowed[rel] {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		scanned++
		imports := map[string]string{}
		var dotImports []string
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			name := p[strings.LastIndex(p, "/")+1:]
			if imp.Name != nil {
				name = imp.Name.Name
			}
			if name == "." {
				dotImports = append(dotImports, p)
				continue
			}
			imports[name] = p
		}
		methodNames := map[*ast.Ident]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && !methodNames[id] {
				for _, p := range dotImports {
					if socketBindFuncs[p][id.Name] {
						sites = append(sites, fmt.Sprintf("%s:%d: %s (dot-imported %s)", rel, fset.Position(id.Pos()).Line, id.Name, p))
					}
				}
				return true
			}
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			methodNames[sel.Sel] = true
			line := fset.Position(sel.Pos()).Line
			if id, ok := sel.X.(*ast.Ident); ok {
				if p, isPkg := imports[id.Name]; isPkg {
					if socketBindFuncs[p][sel.Sel.Name] {
						sites = append(sites, fmt.Sprintf("%s:%d: %s.%s", rel, line, id.Name, sel.Sel.Name))
					}
					return true
				}
			}
			if socketBindMethods[sel.Sel.Name] {
				sites = append(sites, fmt.Sprintf("%s:%d: (value).%s", rel, line, sel.Sel.Name))
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("scanning %s: %v", root, err)
	}
	return sites, scanned
}

// TestNoTestBindsASocket enforces CLAUDE.md's rule for this module (MUX-238):
// no test binds a socket except through harness/pipeserver_test.go, which
// serves HTTP over a pipe. A sandboxed agent cannot listen, so a binding test
// panics before any assertion. The scan must have read the module's test files
// — a walk of the wrong or an empty directory reports no binds and would pass.
func TestNoTestBindsASocket(t *testing.T) {
	sites, scanned := socketBindingSites(t, "..", map[string]bool{"harness/pipeserver_test.go": true})
	if scanned < 10 {
		t.Fatalf("the scan read %d test files under the module root — it is not reading this module", scanned)
	}
	if len(sites) > 0 {
		t.Errorf("tests must not bind a socket — a sandboxed agent cannot listen. Serve HTTP with newPipeServer (harness/pipeserver_test.go) instead:\n  %s",
			strings.Join(sites, "\n  "))
	}
}

// TestSocketGuardFindsABind proves the scan can fail: on a fixture it reports
// an aliased httptest server, a net.Listen, a ListenConfig's Listen and the
// dot-imported NewServer and Listen, each with its file and line, and nothing
// in a file using only httptest's non-binding helpers — qualified or
// dot-imported — or in the allowed file.
func TestSocketGuardFindsABind(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, src string) {
		t.Helper()
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("pkg/bind_test.go", "package pkg\n\nimport (\n\t\"net\"\n\tht \"net/http/httptest\"\n)\n\nfunc binds() {\n\tht.NewServer(nil)\n\tnet.Listen(\"tcp\", \":0\")\n\tvar lc net.ListenConfig\n\tlc.Listen(nil, \"tcp\", \":0\")\n}\n")
	write("pkg/clean_test.go", "package pkg\n\nimport \"net/http/httptest\"\n\nfunc clean() { _ = httptest.NewRecorder() }\n")
	write("pkg/dotbind_test.go", "package pkg\n\nimport (\n\t. \"net\"\n\t. \"net/http/httptest\"\n)\n\nfunc dotBinds() {\n\tNewServer(nil)\n\tListen(\"tcp\", \":0\")\n}\n")
	write("pkg/dotclean_test.go", "package pkg\n\nimport . \"net/http/httptest\"\n\nfunc dotClean() { _ = NewRecorder() }\n")
	write("pkg/pipeserver_test.go", "package pkg\n\nimport \"net/http/httptest\"\n\nfunc helper() { httptest.NewServer(nil) }\n")

	sites, scanned := socketBindingSites(t, dir, map[string]bool{"pkg/pipeserver_test.go": true})
	got := strings.Join(sites, "\n")
	want := "pkg/bind_test.go:9: ht.NewServer\npkg/bind_test.go:10: net.Listen\npkg/bind_test.go:12: (value).Listen\n" +
		"pkg/dotbind_test.go:9: NewServer (dot-imported net/http/httptest)\npkg/dotbind_test.go:10: Listen (dot-imported net)"
	if got != want {
		t.Errorf("fixture scan:\ngot\n%s\nwant\n%s", got, want)
	}
	if scanned != 4 {
		t.Errorf("the scan read %d files, want the four not allowed", scanned)
	}
	if allowed, _ := socketBindingSites(t, dir, nil); !strings.Contains(strings.Join(allowed, "\n"), "pkg/pipeserver_test.go:5: httptest.NewServer") {
		t.Errorf("control: the allowlist is what spares the helper — without it its bind is reported, got %v", allowed)
	}
}
