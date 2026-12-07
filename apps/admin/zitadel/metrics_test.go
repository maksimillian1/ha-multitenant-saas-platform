package zitadel

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func scrape(t *testing.T, d *DriftCheck) string {
	t.Helper()
	rec := httptest.NewRecorder()
	d.MetricsHandler(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
		t.Fatalf("Content-Type %q, want the Prometheus text format", ct)
	}
	return rec.Body.String()
}

func wantLines(t *testing.T, body string, lines ...string) {
	t.Helper()
	for _, l := range lines {
		if !strings.Contains(body, l+"\n") {
			t.Errorf("metrics are missing %q:\n%s", l, body)
		}
	}
}

// Verifies: admin-zitadel AC-16
func TestCredentialDriftMetric(t *testing.T) {
	in30 := driftNow.Add(29 * 24 * time.Hour)
	answers := credentialAnswers(map[string]time.Time{"own": in30}, "pat-1")
	_, c := newFake(t, answers)
	d := &DriftCheck{Client: c, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Accounts: []Account{
			{Name: "admin-app", UserID: "user-admin-app", OwnKeyID: "own"},
			{Name: "iam-admin", UserID: "user-iam-admin"},
		},
		Now: func() time.Time { return driftNow }}

	if body := scrape(t, d); strings.Contains(body, "{account=") {
		t.Errorf("metrics before the first check carry account series:\n%s", body)
	}

	d.Run(context.Background())
	body := scrape(t, d)
	wantLines(t, body,
		"# TYPE admin_service_account_credential_drift_findings gauge",
		`admin_service_account_credential_drift_findings{account="admin-app"} 1`,
		`admin_service_account_credential_drift_findings{account="iam-admin"} 1`,
		"# TYPE admin_service_account_credential_check_failed gauge",
		`admin_service_account_credential_check_failed{account="admin-app"} 0`,
		`admin_service_account_credential_check_failed{account="iam-admin"} 0`,
	)
	if strings.Contains(body, "pat-1") {
		t.Errorf("metrics name a credential:\n%s", body)
	}

	// The PAT is deleted: the next check clears the finding.
	answers["/"+userService+"/ListPersonalAccessTokens"] = `{"result":[]}`
	d.Run(context.Background())
	wantLines(t, scrape(t, d),
		`admin_service_account_credential_drift_findings{account="admin-app"} 0`,
		`admin_service_account_credential_drift_findings{account="iam-admin"} 0`,
	)
}

// Verifies: admin-zitadel AC-16
func TestFailedCheckKeepsDriftFindings(t *testing.T) {
	answers := credentialAnswers(map[string]time.Time{"own": driftNow.Add(time.Hour)}, "pat-1")
	_, c := newFake(t, answers)
	d := &DriftCheck{Client: c, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Accounts: []Account{{Name: "admin-app", UserID: "user-admin-app", OwnKeyID: "own"}},
		Now:      func() time.Time { return driftNow }}
	d.Run(context.Background())

	answers["/"+userService+"/ListKeys"] = `{"result":[`
	d.Run(context.Background())
	wantLines(t, scrape(t, d),
		`admin_service_account_credential_drift_findings{account="admin-app"} 1`,
		`admin_service_account_credential_check_failed{account="admin-app"} 1`,
	)
}
