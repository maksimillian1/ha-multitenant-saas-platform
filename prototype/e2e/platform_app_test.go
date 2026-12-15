package e2e

import (
	"context"
	"strings"
	"testing"
	"time"
)

const operatorSA = "system:serviceaccount:platform-operator:platform-operator"

func appNamespace(t *testing.T) string {
	t.Helper()
	ns := "e2e-app-" + randomID()
	kube(t, time.Minute, "create", "namespace", ns)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_, _ = kubectl(ctx, "delete", "namespace", ns, "--wait=false")
	})
	return ns
}

func applyPlatformApp(t *testing.T, ns, spec string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	manifest := "apiVersion: hamsp.io/v1alpha1\nkind: PlatformApp\nmetadata:\n  name: app\n  namespace: " + ns + "\nspec:\n" + spec
	if out, err := kubectlStdin(ctx, manifest, "apply", "-f", "-"); err != nil {
		t.Fatalf("apply PlatformApp: %v: %s", err, out)
	}
}

func waitPlatformAppReady(t *testing.T, ns string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		out := kube(t, 30*time.Second, "-n", ns, "get", "platformapp", "app", "-o",
			`jsonpath={.status.conditions[?(@.type=="Ready")].status} {.status.observedGeneration} {.metadata.generation}`)
		f := strings.Fields(out)
		if len(f) == 3 && f[0] == "True" && f[1] == f[2] {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("PlatformApp in %s is not Ready after %s: %q", ns, within, out)
		}
		time.Sleep(time.Second)
	}
}

func operatorCan(t *testing.T, verb, resource, ns string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, _ := kubectl(ctx, "auth", "can-i", verb, resource, "-n", ns, "--as", operatorSA)
	return strings.TrimSpace(out) == "yes"
}

func operatorReadsSecrets(t *testing.T, ns string) []string {
	t.Helper()
	var can []string
	for _, verb := range []string{"get", "list", "watch"} {
		if operatorCan(t, verb, "secrets", ns) {
			can = append(can, verb)
		}
	}
	return can
}

// Verifies: platform-app-integration AC-5
func TestOperatorMarksEmptyPlatformAppReady(t *testing.T) {
	state := kube(t, 30*time.Second, "-n", "argocd", "get", "application", "platform-operator", "-o",
		"jsonpath={.status.sync.status} {.status.health.status}")
	if state != "Synced Healthy" {
		t.Fatalf("Argo CD application platform-operator is %q, want Synced Healthy", state)
	}
	ns := appNamespace(t)
	applyPlatformApp(t, ns, "  {}\n")
	waitPlatformAppReady(t, ns, 30*time.Second)
}

// Verifies: platform-app-integration AC-6; T-04
func TestOperatorCannotReadSecretsOutsideApps(t *testing.T) {
	for _, ns := range []string{appNamespace(t), "kube-system", "database", "zitadel", "gateway"} {
		if verbs := operatorReadsSecrets(t, ns); len(verbs) > 0 {
			t.Errorf("the operator may %v secrets in %s", verbs, ns)
		}
	}
	for _, check := range [][2]string{{"*", "*"}, {"create", "clusterroles"}, {"create", "rolebindings"}, {"impersonate", "serviceaccounts"}} {
		if operatorCan(t, check[0], check[1], "default") {
			t.Errorf("the operator may %s %s", check[0], check[1])
		}
	}
}

// Verifies: platform-app-integration T-01
func TestPlatformAppsInTwoNamespacesStayApart(t *testing.T) {
	a, b := appNamespace(t), appNamespace(t)
	applyPlatformApp(t, a, "  host: e2e-a-"+randomID()+".localhost\n")
	applyPlatformApp(t, b, "  host: e2e-b-"+randomID()+".localhost\n")
	waitPlatformAppReady(t, a, 30*time.Second)
	waitPlatformAppReady(t, b, 30*time.Second)

	for _, ns := range []string{a, b} {
		if n := strings.Fields(kube(t, 30*time.Second, "-n", ns, "get", "platformapp", "-o", "name")); len(n) != 1 {
			t.Errorf("%s holds %v, want only its own PlatformApp", ns, n)
		}
		for _, kind := range []string{"secrets", "configmaps", "ciliumnetworkpolicies", "httproutes"} {
			out := kube(t, 30*time.Second, "-n", ns, "get", kind, "-l", "app.kubernetes.io/managed-by=platform-operator", "-o", "name")
			if strings.TrimSpace(out) != "" {
				t.Errorf("the operator wrote %s into %s: %s", kind, ns, out)
			}
		}
	}
}

// The secrets check above notices a grant: with one in place it reports it.
// Verifies: platform-app-integration T-12
func TestSecretsCheckCatchesAGrant(t *testing.T) {
	ns := appNamespace(t)
	kube(t, time.Minute, "-n", ns, "create", "role", "e2e-canary", "--verb=get", "--resource=secrets")
	kube(t, time.Minute, "-n", ns, "create", "rolebinding", "e2e-canary", "--role=e2e-canary",
		"--serviceaccount=platform-operator:platform-operator")
	if verbs := operatorReadsSecrets(t, ns); len(verbs) != 1 || verbs[0] != "get" {
		t.Fatalf("with get on secrets granted the check reports %v, want [get]", verbs)
	}
}
