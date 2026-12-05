package guardrailtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	infraTest = filepath.Join(repo, "tools", "infra-test")
	repoFS    = os.DirFS(repo)
)

func readRepo(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := fs.ReadFile(repoFS, rel)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func runInfraTest(t *testing.T, fixture string, port int) (string, int) {
	t.Helper()
	return run(t, repo, "env", fmt.Sprintf("INFRA_TEST_PORT=%d", port),
		filepath.Join(infraTest, "run.sh"), filepath.Join(data, "infra-test", fixture))
}

// Verifies: guardrails AC-16
func TestInfraTestTerraformFailures(t *testing.T) {
	t.Parallel()
	for i, c := range []struct{ fixture, pattern, notReached string }{
		{"apply-fails", `(?s)== terraform apply\n.*Error:`, "== terraform plan"},
		{"drift", `(?s)== terraform plan: no changes after apply\n.*terraform_data\.fixture`, "== go tests"},
		{"destroy-fails", `(?s)== terraform destroy\n.*Instance cannot be destroyed`, ""},
	} {
		t.Run(c.fixture, func(t *testing.T) {
			t.Parallel()
			out, code := runInfraTest(t, c.fixture, 9311+i)
			refused(t, c.fixture, c.pattern, out, code)
			if c.notReached != "" && strings.Contains(out, c.notReached) {
				t.Errorf("%s: the job went on to %q after the failure", c.fixture, c.notReached)
			}
		})
	}
}

// Verifies: guardrails AC-18
func TestInfraTestSkippedTest(t *testing.T) {
	t.Parallel()
	out, code := runInfraTest(t, "skipped-test", 9314)
	refused(t, "a skipped Go infra test", `go tests were skipped`, out, code)
}

// Verifies: guardrails AC-19
func TestInfraTestOverPermissiveRole(t *testing.T) {
	t.Parallel()
	out, code := runInfraTest(t, "writer-can-delete", 9315)
	refused(t, "the writer role with s3:DeleteObject", `--- FAIL: TestWriterRoleCannotDeleteBackups`, out, code)
	if strings.Contains(out, "--- FAIL: TestWriterRoleCannotDeleteBackups/canary") {
		t.Errorf("the canary failed, so the failure does not show the extra permission:\n%s", tail(out))
	}

	files, err := fs.Glob(repoFS, "tools/infra-test/*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go tests in %s: %v", infraTest, err)
	}
	for _, f := range files {
		for name, body := range testFuncs(t, f) {
			if strings.HasPrefix(name, "Test") && strings.Contains(body, "isAccessDenied(") && !strings.Contains(body, `t.Run("canary"`) {
				t.Errorf("%s: %s checks a refusal without a canary subtest", filepath.Base(f), name)
			}
		}
	}
}

// Verifies: guardrails AC-17
func TestInfraTestEmulatorOnly(t *testing.T) {
	t.Parallel()
	providers := 0
	err := fs.WalkDir(repoFS, "tools/infra-test/terraform", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".tf" {
			return err
		}
		for _, block := range hclBlocks(t, path, `provider "aws"`) {
			providers++
			if !regexp.MustCompile(`allowed_account_ids\s*=\s*\["000000000000"\]`).MatchString(block) {
				t.Errorf("%s: a provider \"aws\" without allowed_account_ids = [\"000000000000\"]", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if providers == 0 {
		t.Error("no provider \"aws\" block found under tools/infra-test/terraform")
	}

	script := string(readRepo(t, "tools/infra-test/run.sh"))
	unset := regexp.MustCompile(`(?m)^unset .*$`).FindString(script)
	for _, v := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE"} {
		if !regexp.MustCompile(`\b` + v + `\b`).MatchString(unset) {
			t.Errorf("run.sh does not unset %s", v)
		}
	}

	files, _ := fs.Glob(repoFS, "tools/infra-test/*_test.go")
	guarded := false
	for _, f := range files {
		for _, body := range testFuncs(t, f) {
			if regexp.MustCompile(`Account\) != "000000000000" \{\s*t\.Fatal`).MatchString(body) {
				guarded = true
			}
		}
	}
	if !guarded {
		t.Error("no Go infra test helper stops when the caller's account is not 000000000000")
	}
}

func testFuncs(t *testing.T, path string) map[string]string {
	t.Helper()
	src := readRepo(t, path)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string]string{}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok {
			funcs[fn.Name.Name] = string(src[fset.Position(fn.Pos()).Offset:fset.Position(fn.End()).Offset])
		}
	}
	return funcs
}

func hclBlocks(t *testing.T, path, header string) []string {
	t.Helper()
	src := string(readRepo(t, path))
	var blocks []string
	for i := strings.Index(src, header); i >= 0; {
		depth, end := 0, -1
		for j := strings.Index(src[i:], "{") + i; j < len(src); j++ {
			if src[j] == '{' {
				depth++
			} else if src[j] == '}' {
				if depth--; depth == 0 {
					end = j + 1
					break
				}
			}
		}
		if end < 0 {
			t.Fatalf("%s: unclosed %s block", path, header)
		}
		blocks = append(blocks, src[i:end])
		next := strings.Index(src[end:], header)
		if next < 0 {
			break
		}
		i = end + next
	}
	return blocks
}
