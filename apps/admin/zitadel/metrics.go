package zitadel

import (
	"fmt"
	"net/http"
	"sort"
)

// A failed check keeps the last findings: a Zitadel outage must not clear a drift alert.
// The names are used by the alerts in deploy/monitoring/rules/admin.rules.yaml.
func (d *DriftCheck) MetricsHandler(rw http.ResponseWriter, _ *http.Request) {
	d.mu.Lock()
	accounts := make([]string, 0, len(d.state))
	for name := range d.state {
		accounts = append(accounts, name)
	}
	sort.Strings(accounts)
	states := make([]accountState, len(accounts))
	for i, name := range accounts {
		states[i] = *d.state[name]
	}
	d.mu.Unlock()

	rw.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = fmt.Fprint(rw, "# HELP admin_service_account_credential_drift_findings Credentials of the service account the admin app did not expect, at the last successful check.\n",
		"# TYPE admin_service_account_credential_drift_findings gauge\n")
	for i, name := range accounts {
		if states[i].checked {
			_, _ = fmt.Fprintf(rw, "admin_service_account_credential_drift_findings{account=%q} %d\n", name, states[i].findings)
		}
	}
	_, _ = fmt.Fprint(rw, "# HELP admin_service_account_credential_check_failed 1 when the last credential check of the service account failed.\n",
		"# TYPE admin_service_account_credential_check_failed gauge\n")
	for i, name := range accounts {
		_, _ = fmt.Fprintf(rw, "admin_service_account_credential_check_failed{account=%q} %d\n", name, boolInt(states[i].failed))
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
