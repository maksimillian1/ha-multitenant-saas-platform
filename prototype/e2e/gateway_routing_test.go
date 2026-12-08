package e2e

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The image is already in the cluster for the tenant network test.
const echoImage = "busybox:1.37"

const echoScript = `mkdir -p /tmp/www/cgi-bin && printf '#!/bin/sh\nprintf "Content-Type: text/plain\\r\\n\\r\\n"\n` +
	`echo "app=$APP path=$REQUEST_URI user=$HTTP_X_USER_ID tenant=$HTTP_X_TENANT_ID"\n' > /tmp/www/cgi-bin/echo && ` +
	`chmod +x /tmp/www/cgi-bin/echo && exec httpd -f -p 8080 -h /tmp/www`

func echoApps(t *testing.T, id string) string {
	t.Helper()
	ns := "e2e-routing-" + id
	var b strings.Builder
	fmt.Fprintf(&b, "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n", ns)
	for _, app := range []string{"app-a", "app-b"} {
		fmt.Fprintf(&b, `---
apiVersion: apps/v1
kind: Deployment
metadata: {name: %[1]s, namespace: %[2]s}
spec:
  replicas: 1
  selector: {matchLabels: {app: %[1]s}}
  template:
    metadata: {labels: {app: %[1]s}}
    spec:
      automountServiceAccountToken: false
      containers:
        - name: echo
          image: %[3]s
          command: [sh, -c, %[4]q]
          env: [{name: APP, value: %[1]s}]
          securityContext: {allowPrivilegeEscalation: false, runAsNonRoot: true, runAsUser: 65534, capabilities: {drop: [ALL]}}
---
apiVersion: v1
kind: Service
metadata: {name: %[1]s, namespace: %[2]s}
spec:
  selector: {app: %[1]s}
  ports: [{port: 8080, targetPort: 8080}]
`, app, ns, echoImage, echoScript)
	}
	applyTemporary(t, b.String())
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	for _, app := range []string{"app-a", "app-b"} {
		if _, err := kubectl(ctx, "-n", ns, "rollout", "status", "deployment/"+app, "--timeout=230s"); err != nil {
			t.Fatal(err)
		}
	}
	return ns
}

// hostRoute sends the hosts from the public Gateway to the API Gateway, as the
// app registry will.
func hostRoute(t *testing.T, id string, hosts ...string) {
	t.Helper()
	applyTemporary(t, fmt.Sprintf(`apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: e2e-routing-%s, namespace: gateway}
spec:
  parentRefs: [{name: public}]
  hostnames: [%s]
  rules:
    - backendRefs: [{name: api-gateway, port: 8080}]
`, id, strings.Join(hosts, ", ")))
}

func routeTable(id, routes string) string {
	return fmt.Sprintf(`apiVersion: v1
kind: ConfigMap
metadata:
  name: e2e-routing-%s
  namespace: gateway
  labels: {hamsp.io/gateway-routes: "true"}
data:
  routes.json: '%s'
`, id, routes)
}

func getOn(t *testing.T, host, path, bearer string, headers ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+host+":30080"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(body))
}

func eventually(t *testing.T, max time.Duration, what string, check func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(max)
	for {
		ok, last := check()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not after %s; last: %s", what, max, last)
		}
		time.Sleep(3 * time.Second)
	}
}

func gatewayRestarts(t *testing.T) string {
	return kube(t, time.Minute, "-n", "gateway", "get", "pods", "-l", "app.kubernetes.io/name=api-gateway",
		"-o", "jsonpath={range .items[*]}{.metadata.name}={.status.containerStatuses[0].restartCount} {end}")
}

// Verifies: gateway-routing AC-5; gateway-tenant-header AC-3; T-01, T-12
func TestGatewayRoutesAppsByHostFromConfigMaps(t *testing.T) {
	id := randomID()
	ns := echoApps(t, id)
	hostA, hostB, unknown := "e2e-a-"+id+".localtest.me", "e2e-b-"+id+".localtest.me", "e2e-zz-"+id+".localtest.me"
	hostRoute(t, id, hostA, hostB, unknown)
	restarts := gatewayRestarts(t)
	removeTable := applyTemporary(t, routeTable(id, fmt.Sprintf(
		`[{"host":"%s","prefix":"/","upstream":"http://app-a.%s.svc:8080"},{"host":"%s","prefix":"/","upstream":"http://app-b.%s.svc:8080"}]`,
		hostA, ns, hostB, ns)))

	tok := token(t, tenA)
	_, _, _, claims := jwtParts(t, tok)
	sub, _ := claims["sub"].(string)

	for host, app := range map[string]string{hostA: "app-a", hostB: "app-b"} {
		want := fmt.Sprintf("app=%s path=/cgi-bin/echo?x=1 user=%s tenant=%s", app, sub, tenA.OrgID)
		eventually(t, 2*time.Minute, host+" routed to "+app, func() (bool, string) {
			status, body := getOn(t, host, "/cgi-bin/echo?x=1", tok, "X-User-Id", "forged-user", "X-Tenant-Id", tenB.OrgID)
			return status == http.StatusOK && body == want, fmt.Sprintf("%d %q, want %q", status, body, want)
		})
	}
	if status, body := getOn(t, hostA, "/cgi-bin/echo", ""); status != http.StatusUnauthorized {
		t.Errorf("no token: %d %s, want 401", status, body)
	}
	if status, body := getOn(t, unknown, "/cgi-bin/echo", tok); status != http.StatusNotFound {
		t.Errorf("host without a route: %d %s, want 404", status, body)
	}

	removeTable()
	eventually(t, 2*time.Minute, "routes gone after the ConfigMap is deleted", func() (bool, string) {
		status, body := getOn(t, hostA, "/cgi-bin/echo", tok)
		return status == http.StatusNotFound, fmt.Sprintf("%d %s", status, body)
	})
	if after := gatewayRestarts(t); after != restarts {
		t.Errorf("gateway pods restarted while the table changed: %s, then %s", restarts, after)
	}
	if status, body := getOn(t, "api.localtest.me", "/items", tok); status != http.StatusOK {
		t.Errorf("ExampleApp's /items on the API host: %d %s, want 200", status, body)
	}
}

// Verifies: gateway-routing AC-6; T-04
func TestGatewayMayOnlyListConfigMaps(t *testing.T) {
	can := func(verb, resource string) bool {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		out, _ := kubectl(ctx, "auth", "can-i", verb, resource, "-n", "gateway", "--as=system:serviceaccount:gateway:api-gateway")
		return strings.TrimSpace(out) == "yes"
	}
	if !can("list", "configmaps") {
		t.Fatal("the gateway may not list ConfigMaps, so it cannot read its route table")
	}
	for _, tc := range [][2]string{
		{"create", "configmaps"}, {"update", "configmap/gateway-routes-platform"}, {"delete", "configmaps"},
		{"update", "configmap/zitadel-jwks"}, {"list", "secrets"}, {"get", "secret/api-gateway-kafka"},
	} {
		if can(tc[0], tc[1]) {
			t.Errorf("the gateway may %s %s", tc[0], tc[1])
		}
	}
}
