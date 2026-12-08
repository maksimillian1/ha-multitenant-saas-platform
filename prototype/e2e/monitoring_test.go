package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

const adminMetricsName = "admin_service_account_credential_drift_findings"

func adminPodIP(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ip, err := retryKubectl(ctx, "-n", "admin", "get", "pod", "-l", "app.kubernetes.io/name=admin",
		"--field-selector=status.phase=Running", "-o", "jsonpath={.items[0].status.podIP}")
	if err != nil || strings.TrimSpace(ip) == "" {
		t.Fatalf("admin pod IP: %q, %v", ip, err)
	}
	return strings.TrimSpace(ip)
}

func fetchesMetrics(t *testing.T, ns, target string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	name := "e2e-metrics-" + randomID()
	script := fmt.Sprintf(`if wget -q -T 5 -O - %s | grep -q %s; then echo net=open; else echo net=blocked; fi`, target, adminMetricsName)
	out, err := kubectl(ctx, "-n", ns, "run", name, "--rm", "-i", "--restart=Never", "--quiet", "--image=busybox:1.37",
		"--overrides="+podOverrides(name, []string{"sh", "-c", script}))
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case strings.Contains(out, "net=open"):
		return true
	case strings.Contains(out, "net=blocked"):
		return false
	}
	t.Fatalf("metrics probe from %s: unexpected output %q", ns, out)
	return false
}

// Verifies: observability T-01, T-04
func TestAdminMetricsStayInsideThePlatform(t *testing.T) {
	t.Run("public host", func(t *testing.T) {
		resp, err := noRedirect().Get(adminWebURL + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(body), adminMetricsName) {
			t.Errorf("GET %s/metrics: status %d serves the admin app's metrics", adminWebURL, resp.StatusCode)
		}
	})

	target := "http://" + adminPodIP(t) + ":9090/metrics"
	tenantNS := "tenant-" + provisionTenant(t, "e2e-metrics")
	for _, tc := range []struct {
		name, from string
		open       bool
	}{
		{"monitoring", "monitoring", true},
		{"tenant namespace", tenantNS, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := fetchesMetrics(t, tc.from, target); got != tc.open {
				t.Errorf("pod in %s to %s: open=%v, want %v", tc.from, target, got, tc.open)
			}
		})
	}
}

var (
	exprLine     = regexp.MustCompile(`^\s*expr:\s*(.*)$`)
	exprGrouping = regexp.MustCompile(`\b(by|without|on|ignoring|group_left|group_right)\s*\([^)]*\)`)
	exprNoise    = regexp.MustCompile(`\{[^}]*\}|\[[^\]]*\]|"[^"]*"`)
	exprIdent    = regexp.MustCompile(`[a-zA-Z_:][a-zA-Z0-9_:]*\s*\(?`)
	exprKeywords = map[string]bool{"and": true, "or": true, "unless": true, "bool": true, "offset": true}
)

func ruleMetrics(t *testing.T) []string {
	t.Helper()
	rules := os.DirFS("../../deploy/monitoring/rules")
	files, err := fs.Glob(rules, "*.rules.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("rules files: %v, %v", files, err)
	}
	names := map[string]bool{}
	for _, f := range files {
		raw, err := fs.ReadFile(rules, f)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			m := exprLine.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			expr := strings.TrimSpace(m[1])
			if expr == "" || strings.HasPrefix(expr, "|") || strings.HasPrefix(expr, ">") {
				t.Fatalf("%s: multi-line expr is not parsed here: %q", f, line)
			}
			expr = exprNoise.ReplaceAllString(exprGrouping.ReplaceAllString(expr, ""), "")
			for _, id := range exprIdent.FindAllString(expr, -1) {
				if strings.HasSuffix(id, "(") || exprKeywords[strings.TrimSpace(id)] {
					continue
				}
				names[strings.TrimSpace(id)] = true
			}
		}
	}
	var out []string
	for n := range names {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Verifies: observability T-02
func TestEveryMetricOfTheAlertRulesIsScraped(t *testing.T) {
	metrics := ruleMetrics(t)
	if len(metrics) == 0 {
		t.Fatal("no metric found in deploy/monitoring/rules")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, m := range metrics {
		t.Run(m, func(t *testing.T) {
			path := "/api/v1/namespaces/monitoring/services/monitoring-prometheus:9090/proxy/api/v1/series?match[]=" + url.QueryEscape(m)
			out, err := retryKubectl(ctx, "get", "--raw", path)
			if err != nil {
				t.Fatal(err)
			}
			var res struct {
				Status string           `json:"status"`
				Data   []map[string]any `json:"data"`
			}
			if err := json.Unmarshal([]byte(out), &res); err != nil {
				t.Fatalf("decode %s: %v", out, err)
			}
			if res.Status != "success" || len(res.Data) == 0 {
				t.Errorf("Prometheus has no series %s: the rules use a metric nobody exports", m)
			}
		})
	}
}
