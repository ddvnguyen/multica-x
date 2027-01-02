package main

// broker_env_passed_test.go — every MMX_AGENT_* / MULTICA_AGENT_WEB_ACCESS_*
// knob the broker code reads has to reach the backend container.
//
// Same load-bearing pair as the WeCom test (wecom_env_documented_test.go):
// .env.example is where an operator learns the knob exists, and
// docker-compose.selfhost.yml is what forwards it into the backend container.
// Compose only passes what its environment: block names, so a variable missing
// there is set on the host, ignored, and silent about it (M-1141).

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var brokerEnvName = regexp.MustCompile(`^(MMX_AGENT_[A-Z0-9_]+|MULTICA_AGENT_WEB_ACCESS_[A-Z0-9_]+)$`)

func TestEveryBrokerEnvVarIsDocumentedAndPassedIntoTheContainer(t *testing.T) {
	t.Parallel()

	seen := map[string]bool{}
	roots := []string{
		filepath.Join(repoRoot, "server", "internal"),
		filepath.Join(repoRoot, "server", "cmd", "server"),
	}
	for _, root := range roots {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() || !strings.HasSuffix(path, ".go") {
				return nil
			}
			if strings.HasSuffix(path, "_test.go") {
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !strings.Contains(string(body), "MMX_AGENT_") &&
				!strings.Contains(string(body), "MULTICA_AGENT_WEB_ACCESS_") {
				return nil
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, body, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING || len(lit.Value) < 2 {
					return true
				}
				name := lit.Value[1 : len(lit.Value)-1]
				if brokerEnvName.MatchString(name) {
					seen[name] = true
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}

	var read []string
	for name := range seen {
		read = append(read, name)
	}
	sort.Strings(read)

	if len(read) < 8 {
		t.Fatalf("found only %v — the broker code reads more than that, so this test is no longer looking where the variables are", read)
	}

	envExample := readRepoFile(t, ".env.example")
	compose := readRepoFile(t, "docker-compose.selfhost.yml")

	for _, name := range read {
		if !hasLinePrefix(envExample, name+"=") {
			t.Errorf("broker code reads %s, but .env.example has no %s= line.\n"+
				"An operator has no other list of these; add the line and the paragraph above it that says what the value does.",
				name, name)
		}
		if !hasLinePrefix(compose, name+":") {
			t.Errorf("broker code reads %s, but the backend service in docker-compose.selfhost.yml does not pass it in.\n"+
				"Compose forwards only what its environment: block names, so setting %s on the host reaches the container as an empty string and the deployment silently runs on the built-in default.",
				name, name)
		}
	}
}
