package guardrailtest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func contractRepo(t *testing.T, stage string) *hookRepo {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "wt")
	if out, code := run(t, repo, "git", "clone", "-q", "--shared", repo, dir); code != 0 {
		t.Fatalf("clone: %s", out)
	}
	r := &hookRepo{t: t, dir: dir}
	r.git("config", "user.name", "guardrailtest")
	r.git("config", "user.email", "guardrailtest@example.invalid")
	r.git("config", "core.hooksPath", "/dev/null")
	for _, f := range []string{".github/contract-check/usage-event.sh", "deploy/gateway/api-gateway.yaml"} {
		r.copy(filepath.Join(repo, f), f)
	}
	contracts := "docs/contracts/usage-event"
	if err := filepath.WalkDir(filepath.Join(repo, contracts), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(repo, p)
		r.copy(p, rel)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.setStage(stage)
	r.git("add", "-A")
	r.git("commit", "-q", "--allow-empty", "-m", "base")
	r.git("tag", "base")
	return r
}

func (r *hookRepo) setStage(stage string) {
	r.t.Helper()
	const f = "docs/features/usage-ingest.yaml"
	b, err := os.ReadFile(filepath.Join(repo, f))
	if err != nil {
		r.t.Fatal(err)
	}
	s := regexp.MustCompile(`(?m)^stage: .*\n`).ReplaceAllString(string(b), "")
	if stage != "" {
		s = strings.Replace(s, "\ncritical:", "\nstage: "+stage+"\ncritical:", 1)
	}
	r.write(f, s)
}

func (r *hookRepo) editSchema() {
	r.t.Helper()
	const f = "docs/contracts/usage-event/schemas/event.v1.json"
	b, err := os.ReadFile(filepath.Join(r.dir, f))
	if err != nil {
		r.t.Fatal(err)
	}
	r.write(f, strings.Replace(string(b), `"title": "Usage event v1"`, `"title": "Usage event v1, edited"`, 1))
}

func (r *hookRepo) contractCheck() (string, int) {
	r.t.Helper()
	return run(r.t, r.dir, "bash", ".github/contract-check/usage-event.sh", "base")
}

// Verifies: usage-metrics AC-3
func TestSchemaChangeFollowsStage(t *testing.T) {
	for _, stage := range []string{"", "alpha", "beta"} {
		r := contractRepo(t, stage)
		r.editSchema()
		r.git("commit", "-q", "-am", "edit in place")
		out, code := r.contractCheck()
		passed(t, "in-place schema change with usage-ingest at stage "+stage, out, code)
	}

	r := contractRepo(t, "stable")
	r.editSchema()
	r.git("commit", "-q", "-am", "edit in place")
	out, code := r.contractCheck()
	refused(t, "in-place schema change with usage-ingest stable", `versioned schemas changed`, out, code)

	r = contractRepo(t, "stable")
	r.editSchema()
	r.setStage("beta")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "lower the stage and edit in place")
	out, code = r.contractCheck()
	refused(t, "in-place schema change that lowers the stage from stable", `versioned schemas changed`, out, code)
}
