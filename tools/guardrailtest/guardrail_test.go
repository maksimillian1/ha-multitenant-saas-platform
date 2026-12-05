// Tests of the guardrails themselves: each check must refuse the bad change it
// is for, and pass where an owner decision says it must pass.
//
// The hook tests need git, jq, lefthook, golangci-lint, gitleaks and the admin
// SPA's node_modules (pnpm install); the scanner tests need govulncheck, pnpm,
// docker and trivy. A missing tool fails the test: a skipped test is not a pass.
package guardrailtest

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	repo = mustRepoRoot()
	data = must(filepath.Abs("testdata"))
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func mustRepoRoot() string {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(out))
}

// run returns the combined output and the exit code of name in dir.
func run(t *testing.T, dir, name string, args ...string) (string, int) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Fatalf("%s is not on PATH", name)
	}
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "NO_COLOR=1")
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("%s %v: %v", name, args, err)
	}
	return string(out), code
}

func refused(t *testing.T, what, pattern, out string, code int) {
	t.Helper()
	if code == 0 || !regexp.MustCompile(pattern).MatchString(out) {
		t.Errorf("%s: want a failure matching %q, got exit %d:\n%s", what, pattern, code, tail(out))
	}
}

func passed(t *testing.T, what, out string, code int) {
	t.Helper()
	if code != 0 {
		t.Errorf("%s: want success, got exit %d:\n%s", what, code, tail(out))
	}
}

func tail(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > 30 {
		lines = lines[len(lines)-30:]
	}
	return strings.Join(lines, "\n")
}

// hookRepo clones the repository into a temp dir with the guardrail files of
// the working tree, so uncommitted changes to them are tested too.
type hookRepo struct {
	t   *testing.T
	dir string
}

func newHookRepo(t *testing.T) *hookRepo {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "wt")
	if out, code := run(t, repo, "git", "clone", "-q", "--shared", repo, dir); code != 0 {
		t.Fatalf("clone: %s", out)
	}
	r := &hookRepo{t: t, dir: dir}
	r.git("config", "user.name", "guardrailtest")
	r.git("config", "user.email", "guardrailtest@example.invalid")
	r.git("config", "core.hooksPath", "/dev/null")
	for _, f := range []string{"lefthook.yml", ".golangci.yml", ".claude/hooks/pre-commit.sh"} {
		r.copy(filepath.Join(repo, f), f)
	}
	spa := "apps/admin/ui/app/node_modules"
	if _, err := os.Stat(filepath.Join(repo, spa)); err != nil {
		t.Fatalf("missing %s: run pnpm install in apps/admin/ui/app", spa)
	}
	if err := os.Symlink(filepath.Join(repo, spa), filepath.Join(dir, spa)); err != nil {
		t.Fatal(err)
	}
	r.git("add", "-A", "--", "lefthook.yml", ".golangci.yml", ".claude/hooks/pre-commit.sh")
	r.git("commit", "-q", "--allow-empty", "-m", "base")
	return r
}

func (r *hookRepo) git(args ...string) string {
	r.t.Helper()
	out, code := run(r.t, r.dir, "git", args...)
	if code != 0 {
		r.t.Fatalf("git %v: %s", args, out)
	}
	return strings.TrimSpace(out)
}

func (r *hookRepo) copy(src, dst string) {
	r.t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		r.t.Fatal(err)
	}
	r.write(dst, string(b))
}

func (r *hookRepo) write(dst, content string) {
	r.t.Helper()
	p := filepath.Join(r.dir, dst)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// stage copies a fixture from testdata/hooks to dst and stages it.
func (r *hookRepo) stage(fixture, dst string) {
	r.t.Helper()
	r.copy(filepath.Join(data, "hooks", fixture), dst)
	r.git("add", dst)
}

func (r *hookRepo) reset() {
	r.t.Helper()
	r.git("reset", "-q", "--hard", "HEAD")
	r.git("clean", "-qfd")
}

func (r *hookRepo) hook() (string, int) {
	r.t.Helper()
	return run(r.t, r.dir, "lefthook", "run", "pre-commit", "--no-tty")
}

func (r *hookRepo) lint(app string, args ...string) (string, int) {
	r.t.Helper()
	args = append(append([]string{"run", "--allow-parallel-runners"}, args...), "./...")
	return run(r.t, filepath.Join(r.dir, "apps", app), "golangci-lint", args...)
}

// claude feeds command to the Claude Code hook the way Claude Code does.
func (r *hookRepo) claude(command string) (string, int) {
	r.t.Helper()
	payload, _ := json.Marshal(map[string]any{
		"tool_name":  "Bash",
		"tool_input": map[string]string{"command": command},
		"cwd":        r.dir,
	})
	cmd := exec.Command(filepath.Join(r.dir, ".claude/hooks/pre-commit.sh"))
	cmd.Dir = r.dir
	cmd.Stdin = strings.NewReader(string(payload))
	cmd.Env = append(os.Environ(), "NO_COLOR=1")
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return string(out), ee.ExitCode()
	} else if err != nil {
		r.t.Fatal(err)
	}
	return string(out), 0
}

const gwFile = "apps/gateway/core/zz_hooktest.go"

// Verifies: guardrails AC-1
func TestSecret(t *testing.T) {
	r := newHookRepo(t)
	// Random, so this repository holds no secret for gitleaks to find.
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	r.write(gwFile, fmt.Sprintf("package core\n\nconst hookTestToken = \"ghp_%x\"\n", b))
	r.git("add", gwFile)
	out, code := r.hook()
	refused(t, "pre-commit with a staged secret", `leaks found: [1-9]`, out, code)

	r.git("commit", "-q", "-m", "secret")
	out, code = run(t, r.dir, "gitleaks", "git", "--redact", "--no-banner", "--log-opts=HEAD~1..HEAD", ".")
	refused(t, "CI gitleaks on the pull request's commits", `leaks found: [1-9]`, out, code)
}

// Verifies: guardrails AC-2
func TestNoLint(t *testing.T) {
	r := newHookRepo(t)
	r.stage("nolint.go", gwFile)
	out, code := r.hook()
	refused(t, "pre-commit", `nolintlint`, out, code)
	out, code = r.lint("gateway", "--config", "../../.golangci.yml")
	refused(t, "CI lint", `nolintlint`, out, code)
}

// Verifies: guardrails AC-3
func TestLintBaseline(t *testing.T) {
	r := newHookRepo(t)
	r.stage("old.go", "apps/gateway/core/zz_old.go")
	r.git("commit", "-q", "-m", "old finding")
	r.stage("clean.go", gwFile)
	out, code := r.hook()
	passed(t, "pre-commit with a finding only in unchanged lines", out, code)
	out, code = r.lint("gateway", "--config", "../../.golangci.yml")
	refused(t, "CI lint on an old finding", `errcheck`, out, code)

	r.git("reset", "-q", "--hard", "HEAD~1")
	r.reset()
	r.stage("new.go", gwFile)
	out, code = r.hook()
	refused(t, "pre-commit with a new finding", `errcheck`, out, code)
}

// Verifies: guardrails AC-4
func TestGoFmt(t *testing.T) {
	r := newHookRepo(t)
	r.stage("fmt.go", gwFile)
	index := r.git("rev-parse", ":"+gwFile)
	out, code := r.hook()
	refused(t, "go-fmt shows the diff", `\+func hookTestFmt\(\) \{\}`, out, code)
	want, _ := os.ReadFile(filepath.Join(data, "hooks", "fmt.go"))
	got, _ := os.ReadFile(filepath.Join(r.dir, gwFile))
	if string(got) != string(want) || r.git("rev-parse", ":"+gwFile) != index {
		t.Error("go-fmt changed the file or the index")
	}
}

// Verifies: guardrails AC-5
func TestDepguard(t *testing.T) {
	r := newHookRepo(t)
	r.stage("dep.go", "apps/usage/internal/core/zz_dep.go")
	out, code := r.hook()
	refused(t, "pre-commit", `depguard`, out, code)
	out, code = r.lint("usage")
	refused(t, "CI boundaries lint", `depguard`, out, code)
}

// Verifies: guardrails AC-6
func TestSPA(t *testing.T) {
	r := newHookRepo(t)
	r.stage("types.ts", "apps/admin/ui/app/src/zz_types.ts")
	out, code := r.hook()
	refused(t, "pre-commit with a tsc error", `TS2322|not assignable`, out, code)

	r.reset()
	r.stage("hooks.ts", "apps/admin/ui/app/src/zz_hooks.ts")
	out, code = r.hook()
	refused(t, "pre-commit with an oxlint error", `rules-of-hooks`, out, code)
}

// Verifies: guardrails AC-7
func TestClaudeHook(t *testing.T) {
	r := newHookRepo(t)
	if out, code := r.claude("ls -la"); code != 0 {
		t.Errorf("a non-commit command: exit %d:\n%s", code, out)
	}
	for _, c := range []string{"git commit --no-verify -m x", "git commit -n -m x", "git commit -am x --no-verify"} {
		if out, code := r.claude(c); code != 2 {
			t.Errorf("%q: want exit 2, got %d:\n%s", c, code, out)
		}
	}

	r.stage("fmt.go", gwFile)
	if out, code := r.claude("git commit -m x"); code != 0 {
		t.Errorf("a fully staged unformatted file: exit %d:\n%s", code, out)
	}
	if !strings.Contains(r.git("show", ":"+gwFile), "\nfunc hookTestFmt() {}") {
		t.Error("the hook did not format and stage a fully staged file")
	}

	r.reset()
	r.stage("fmt.go", gwFile)
	f, _ := os.OpenFile(filepath.Join(r.dir, gwFile), os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString("\n// unstaged\n")
	_ = f.Close()
	index := r.git("rev-parse", ":"+gwFile)
	if out, code := r.claude("git commit -m x"); code != 2 {
		t.Errorf("a partly staged file: want exit 2, got %d:\n%s", code, out)
	}
	if r.git("rev-parse", ":"+gwFile) != index {
		t.Error("the hook changed the index of a partly staged file")
	}

	r.reset()
	r.stage("new.go", gwFile)
	out, code := r.claude("git commit -m x")
	if code != 2 || !strings.Contains(out, "errcheck") {
		t.Errorf("a lint finding: want exit 2 with errcheck, got %d:\n%s", code, out)
	}
}

// Verifies: guardrails AC-9
func TestSkillRefs(t *testing.T) {
	agents, _ := os.ReadFile(filepath.Join(repo, "AGENTS.md"))
	if !regexp.MustCompile(`(?m)^## Guardrails$`).Match(agents) {
		t.Error("AGENTS.md has no Guardrails section")
	}
	for _, s := range []string{"feature-clarify", "feature-plan", "feature-verify"} {
		b, _ := os.ReadFile(filepath.Join(repo, ".agents/skills", s, "SKILL.md"))
		if !strings.Contains(string(b), "AGENTS.md`, section Guardrails") {
			t.Errorf("%s does not reference the Guardrails", s)
		}
	}
}

// Verifies: guardrails AC-10
func TestGovulncheck(t *testing.T) {
	out, code := run(t, filepath.Join(data, "vulnerable-go"), "govulncheck", "./...")
	refused(t, "govulncheck on a reachable vulnerability", `GO-2022-1059`, out, code)
}

// Verifies: guardrails AC-11
func TestPnpmAudit(t *testing.T) {
	audit := []string{"audit", "--prod", "--audit-level", "high"}
	out, code := run(t, filepath.Join(data, "pnpm-prod"), "pnpm", audit...)
	refused(t, "a production dependency with a critical advisory", `GHSA-xvch-5gv4-984h`, out, code)
	out, code = run(t, filepath.Join(data, "pnpm-dev"), "pnpm", audit...)
	passed(t, "the same advisory in a dev dependency only", out, code)
}

// Verifies: guardrails AC-12
func TestTrivyImage(t *testing.T) {
	const img = "guardrailtest/vulnerable-image"
	if out, code := run(t, data, "docker", "build", "-q", "-t", img, "vulnerable-image"); code != 0 {
		t.Fatalf("docker build: %s", out)
	}
	out, code := run(t, data, "trivy", "image", "-q", "--severity", "HIGH,CRITICAL", "--ignore-unfixed", "--exit-code", "1", img)
	refused(t, "a HIGH or CRITICAL vulnerability with a fixed version", `CVE-[0-9]+-[0-9]+`, out, code)
	wf, _ := os.ReadFile(filepath.Join(repo, ".github/workflows/security.yml"))
	if !strings.Contains(string(wf), "--ignore-unfixed") {
		t.Error("the image scan in CI does not pass --ignore-unfixed")
	}
}

func trivyConfig(t *testing.T, args ...string) (string, int) {
	t.Helper()
	return run(t, data, "trivy", append([]string{"config", "-q", "--severity", "HIGH,CRITICAL", "--exit-code", "1"}, args...)...)
}

// Verifies: guardrails AC-13
func TestTrivyConfig(t *testing.T) {
	out, code := trivyConfig(t, "k8s-high")
	refused(t, "a privileged container", `KSV-?0*17`, out, code)
	out, code = trivyConfig(t, "k8s-low")
	passed(t, "a manifest with only LOW and MEDIUM findings", out, code)
}

// Verifies: guardrails AC-14
func TestTrivyIgnoreExpiry(t *testing.T) {
	out, code := trivyConfig(t, "--ignorefile", "trivyignore-future.yaml", "k8s-high")
	passed(t, "an ignored finding before its expired_at", out, code)
	out, code = trivyConfig(t, "--ignorefile", "trivyignore-past.yaml", "k8s-high")
	refused(t, "an ignored finding after its expired_at", `KSV-?0*17`, out, code)
}
