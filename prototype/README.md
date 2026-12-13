# Prototype: local kind cluster

A local Kubernetes cluster that runs the walking skeleton (HAMSP-5) and the usage pipeline (HAMSP-26):

```
client → Cilium Gateway API (Envoy, routes by host)
       → API Gateway (Go, apps/gateway: JWT, x-tenant-id, routes by path)
       → ExampleApp (Go) → PgBouncer (CNPG Pooler, transaction mode) → PostgreSQL with RLS

API Gateway → UsageWriteAPI → Kafka (Strimzi) → Usage Writer → PgBouncer → usage cluster (PostgreSQL 18 + TimescaleDB)
```

Every API call through the API Gateway becomes one usage event ([contract](../docs/contracts/usage-event/README.md), [ADR-0005](../docs/adr/0005-kafka-on-strimzi.md), [ADR-0006](../docs/adr/0006-usage-store.md), [ADR-0007](../docs/adr/0007-usage-event-deduplication.md)). The usage database runs on its own CNPG cluster with TimescaleDB under the Timescale License ([ADR-0008](../docs/adr/0008-usage-store-on-timescaledb.md)).

The two gateway layers are described in [ADR-0004](../docs/adr/0004-api-gateway-go-service.md).

Zitadel issues the tokens. Everything except Cilium and ArgoCD is deployed by ArgoCD, one Application per directory, namespace = directory name (`k8s/apps-applicationset.yaml`):

* `k8s/apps/<name>`: a kustomize overlay on [`deploy/<name>`](../deploy), or an app only kind runs. The overlays add the dev Secrets, the `:dev` image tags (`k8s/components/kind-images`), the `*.localhost:30080` hosts (`k8s/components/localhost`) and backups to MinIO (`k8s/components/minio-backup`).
* `k8s/charts/<name>`: the chart in `deploy/<name>` with kind's `values.yaml` and kind-only manifests next to it.

`deploy/` holds what ArgoCD would run on any cluster, with the platform's domain as the placeholder `platform.example`; `prototype/` holds what only kind needs.

| Application | What |
|---|---|
| `cnpg-system` | CloudNativePG operator |
| `minio` | S3 for Barman backups (kind only) |
| `database` | Main PostgreSQL cluster, roles, PgBouncer |
| `usage-db` | Usage cluster: PostgreSQL 18 with TimescaleDB (ImageVolume), the `usage` database, roles, PgBouncer |
| `zitadel` | Zitadel with its own database in the same cluster |
| `exampleapp` | ExampleApp, its migration job and network policy |
| `exampleweb` | ExampleApp's tenant web page, on `exampleweb.localhost` |
| `gateway` | Public Gateway (Cilium Gateway API, host network port 30080) and the API Gateway service |
| `kafka` | Strimzi operator, a Kafka cluster of 3 dual-role KRaft nodes and the `usage-events` topic |
| `usage` | UsageWriteAPI, Usage Writer and the job that migrates the `usage` database |
| `tenants` | Tenant Management and its migration job |
| `admin` | Super admin app (Go BFF with a React SPA, ADR-0009) behind a Zitadel browser sign-in, on `admin.localhost`; it manages Zitadel's organizations, users and role assignments |
| `monitoring` | Prometheus and Alertmanager with the platform's alert rules ([Alerts](#alerts)) |

Secrets in `prototype/` are for this local cluster only.

## Run

Needs Docker (about 8 GB of memory for the cluster; Kafka takes about 2 GB of it), kind, kubectl, helm, jq and Go.
ArgoCD pulls the manifests from GitHub, so push your branch first.

```bash
./prototype/create-cluster.sh
```

```bash
./prototype/bootstrap-tenants.sh
```

```bash
go test -C prototype/e2e -count=1 -v ./...
```

`create-cluster.sh` recreates the kind cluster `cngp-demo`, installs the Gateway API CRDs, Cilium (with Gateway API) and ArgoCD, builds the `apps/exampleapp`, `apps/gateway`, `apps/usage` and `apps/admin` images and loads them into kind (the usage cluster pulls the TimescaleDB extension image from GHCR, `images/timescaledb`), and points ArgoCD at the current branch (`GITOPS_REVISION` overrides it).

### Kafka cluster CA

Every Kafka client connects to `usage-kafka` over TLS and trusts only its cluster CA (HAMSP-31). The CA is ours, not one Strimzi generates (`generateCertificateAuthority: false`), so it exists before the cluster does. Its private key never goes to Git: each developer creates one for their own kind cluster.

`create-cluster.sh` runs `prototype/kafka-ca.sh`, which does it all. It keeps the CA in `prototype/.kafka-ca/` (git-ignored) and loads it as Secrets: `usage-kafka-cluster-ca-cert` and `usage-kafka-cluster-ca` in namespace `kafka`, and `usage-kafka-ca` (the certificate only) in `usage`, `gateway` and `tenants`. Run it again at any time; it changes nothing when the Secrets are up to date.

The same by hand:

```bash
mkdir -p prototype/.kafka-ca && cd prototype/.kafka-ca
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:4096 -out ca.key
openssl req -x509 -new -key ca.key -days 3650 -subj "/O=hamsp/CN=usage-kafka cluster CA (kind)" \
  -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign" -out ca.crt
```

```bash
kubectl -n kafka create secret generic usage-kafka-cluster-ca-cert --from-file=ca.crt=prototype/.kafka-ca/ca.crt
kubectl -n kafka create secret generic usage-kafka-cluster-ca --from-file=ca.key=prototype/.kafka-ca/ca.key
kubectl -n kafka label secret usage-kafka-cluster-ca-cert usage-kafka-cluster-ca strimzi.io/kind=Kafka strimzi.io/cluster=usage-kafka
kubectl -n kafka annotate secret usage-kafka-cluster-ca-cert strimzi.io/ca-cert-generation=0
kubectl -n kafka annotate secret usage-kafka-cluster-ca strimzi.io/ca-key-generation=0
```

```bash
for ns in usage gateway tenants; do kubectl -n $ns create secret generic usage-kafka-ca --from-file=ca.crt=prototype/.kafka-ca/ca.crt; done
```

The Secrets must exist before ArgoCD creates the Kafka cluster; without them the brokers do not start.

**A cluster that runs on a CA Strimzi generated** (created before HAMSP-31): `kafka-ca.sh` replaces it without downtime. It keeps the old certificate trusted under `ca-<expiry>.crt` and raises both generations, so Strimzi rolls the brokers onto the new CA. When `kubectl -n kafka get kafka usage-kafka` is Ready again, drop the old certificate:

```bash
./prototype/kafka-ca.sh --finish
```

`bootstrap-tenants.sh` waits for Zitadel, creates the organizations `tenant-a` and `tenant-b` with one machine user each, and writes their client credentials to `prototype/.tenants.json` (git-ignored). It also sets the access token lifetime to 60 s for the expiry test.

It also creates the Zitadel project `platform-api`. Its ID is the audience every token must carry (HAMSP-22). Zitadel generates the ID, so the script writes it to the ConfigMap `gateway/api-gateway-audience` and restarts the API Gateway. Until the script has run, the API Gateway pods wait in `CreateContainerConfigError` and ArgoCD shows the `gateway` app as Degraded.

The e2e tests take about ten minutes, most of it the usage outage tests (UsageWriteAPI unreachable for 60 s, the usage database unreachable for 5 minutes, a Kafka broker deleted). `-short` skips them and the token expiry test. The outage tests add temporary `CiliumNetworkPolicy` deny rules and remove them at the end.

Usage events, as the superuser:

```bash
kubectl -n usage-db exec usage-pg-cluster-1 -c postgres -- psql -U postgres -d usage \
  -c "SELECT tenant_id, attributes->>'path', attributes->>'status', event_time FROM usage_events ORDER BY event_time DESC LIMIT 10"
```

The API Gateway's usage counters (sent, dropped, failed attempts) are on its metrics port 9090: `kubectl -n gateway port-forward deploy/api-gateway 9090` and `curl localhost:9090/metrics`.

The CNPG operator is 1.30. A cluster created with CNPG 1.23 (before HAMSP-25) cannot jump to 1.30 directly: 1.30 rejects the plain-HTTP status port of instances created before 1.24. Upgrade it through 1.29.1 first and let the instances roll (commit `62b33ae`), then to 1.30. On such a cluster the old `usage` database and roles in `main-pg-cluster` are dropped by the `legacy-usage` Database resource and `ensure: absent` roles once PgBouncer closes its idle server connections to them (`server_idle_timeout`, 10 minutes). CNPG retries the roles only on its next reconcile of `main-pg-cluster` (any change to the Cluster, a switchover, or the periodic resync), so they can outlive the database for a while.

Known issue: in host network mode Cilium 1.19 never sets an address on the Gateway, so it stays `Programmed=False` (`AddressNotAssigned`) and ArgoCD shows the `gateway` app as Progressing. Traffic on port 30080 works.

## Try it by hand

```bash
TENANT=$(jq -r '.tenants[0] | "\(.client_id):\(.client_secret)"' prototype/.tenants.json)
AUD=$(jq -r .audience prototype/.tenants.json)
TOKEN=$(curl -s --connect-to zitadel.localhost:30080:127.0.0.1:30080 -u "$TENANT" \
  -d "grant_type=client_credentials&scope=openid urn:zitadel:iam:user:resourceowner urn:zitadel:iam:org:project:id:${AUD}:aud" \
  http://zitadel.localhost:30080/oauth/v2/token | jq -r .access_token)
curl -s --connect-to api.localhost:30080:127.0.0.1:30080 -H "Authorization: Bearer $TOKEN" \
  -d '{"name":"hello"}' http://api.localhost:30080/items
```

`*.localhost` resolves to 127.0.0.1 in browsers and curl, but not in the macOS resolver that Go and Node use; `--connect-to` works for every client.

The same in a browser: `go run -C prototype/authdemo .` and open http://127.0.0.1:8090. The page gets tokens for both tenants, shows their claims, calls the API with a valid, missing or tampered token and runs the auth and isolation checks in one click. It reads the client secrets from `.tenants.json` and proxies to port 30080, so it is for this local cluster only.

## Super admin app

`apps/admin` serves a React SPA at http://admin.localhost:30080 (ADR-0009). Without a session it redirects to Zitadel's login. Zitadel lets in only users with a role in the project `platform-admin` (`projectRoleCheck`). The API requires the `super-admin` role, taken from the ID token; a user without it gets the access denied page. The session is an encrypted cookie that lasts an hour; the tokens stay on the server.

The pages manage what lives in Zitadel (HAMSP-34):

| Page | What |
|---|---|
| Overview | Counts of organizations, human and machine users and projects; the admin's session and roles |
| Organizations | Search, filter by state; create, rename, deactivate, activate and delete an organization; its users and projects |
| Users | Users of every organization: search, filter by organization, type and state; create humans and machine users; edit, set a password, lock, deactivate, delete; generate a machine user's client secret; add, change and remove role assignments |
| Projects | Read only: projects, their roles and who holds them |

Deleting an organization deletes it in Zitadel only: the tenant's rows in PostgreSQL and its usage events stay (tenant lifecycle, HAMSP-6). The app does not let the admin lock, deactivate or delete their own user or the service account, deactivate or delete their organizations, or change their own role assignments.

The app calls Zitadel's v2 APIs (Connect with JSON) as its own service account `admin-app`, a machine user with the instance roles `IAM_ORG_MANAGER` and `IAM_BRANDING_MANAGER` (a custom role that may only read and change the instance's policies, defined in `deploy/zitadel/values.yaml`), never with the admin's token. The app holds no long-lived token: it signs a JWT with the account's key (JWT profile, RFC 7523) and gets an access token that lives 60 seconds, renewed before it expires (HAMSP-36). Zitadel's audit trail therefore shows `admin-app` as the editor; the app's log has a line `admin change` with the admin's user ID, the route, the target and the status for every change. State-changing requests need the header `X-Requested-With: XMLHttpRequest` and must come from the app's origin (CSRF).

`bootstrap-tenants.sh` sets it up. It switches the instance to Zitadel's built-in login (the instance requires Login V2, which this cluster does not deploy), creates the project, the role and an OIDC web app, writes the app's client and a session key to the Secret `admin/admin-oidc`, creates the service account `admin-app` with a key (new on every run, valid for 30 days; the old keys and any personal access token are deleted) in the field `key.json` of the Secret `admin/admin-zitadel`, which the app reads as a file, deletes the old second account `admin-app-instance` if it exists, gives the IAM admin `iam-admin` a new 30-day key in the Secret `zitadel/iam-admin` and deletes its personal access token and the Secret `zitadel/iam-admin-pat`, and creates three human users in the IAM admin's organization: `super-admin` with the role (all pages), `viewer` with the role `viewer` only (access denied page) and `regular-user` with no role (Zitadel refuses the sign-in). Their passwords are new on every run:

```bash
jq -r '.admin.users[] | "\(.username)  \(.password)  roles: \(.roles)"' prototype/.tenants.json
```

Zitadel may offer to set up a second factor after the password; skip it.

Run `bootstrap-tenants.sh` again before the 30 days are over; the app's key and the IAM admin's key are replaced, and the app picks up its new key when its pod restarts. Every 5 minutes the app also checks both accounts and logs an `ERROR` event `service_account_credential_drift` for a personal access token, a key it does not use, a second key or a key valid for more than 30 days. It counts them per account on a separate metrics port (`:9090/metrics`, not on the public route), and Prometheus alerts on them: see [Alerts](#alerts).

The Zitadel client has an integration test that runs against this cluster with the service account's key. It creates and deletes an organization with a human and a machine user, and assigns and revokes a role in `platform-admin`. The key goes to a file only you can read:

```bash
(umask 077; kubectl -n admin get secret admin-zitadel -o jsonpath='{.data.key\.json}' | base64 -d > /tmp/admin-app-key.json)
```

```bash
ZITADEL_TEST_URL=http://zitadel.localhost:30080 \
ZITADEL_TEST_KEY_FILE=/tmp/admin-app-key.json \
go test -C apps/admin -count=1 -run TestIntegration -v ./zitadel/
```

### Login branding

The Branding tab of an organization and the Platform branding page edit Zitadel's label policies (HAMSP-37): colors for light and dark, theme mode, two flags, and the logo, icon and font. Changes go to a draft, which a preview shows; **Publish** makes the Zitadel login show it. An organization without its own branding shows the platform's, and **Reset to platform branding** removes its own. The admin app takes its primary color, logo and icon from the published platform branding.

The platform branding is the instance's label policy; `admin-app` changes it through its role `IAM_BRANDING_MANAGER`, so no account with `IAM_OWNER` is needed. The integration test publishes branding for `tenant-a` and checks the login's CSS for `tenant-a`, `tenant-b` and the platform, and saves and restores a draft of the platform branding; it restores what it changed. It uses the key file from above:

```bash
ZITADEL_TEST_URL=http://zitadel.localhost:30080 \
ZITADEL_TEST_KEY_FILE=/tmp/admin-app-key.json \
go test -C apps/admin -count=1 -run TestBrandingIntegration -v ./zitadel/
```

The SPA lives in `apps/admin/ui/app` (Node 22, `.nvmrc`); `npm test` runs its tests (Vitest, jsdom), which render the real pages against a stubbed API. `npm run dev` proxies `/api` and `/auth` to a Go server on `localhost:8080`; signing in through it needs `PUBLIC_URL=http://localhost:5173` and that callback URL added to the Zitadel app, which the bootstrap does not do. The API is described in `apps/admin/openapi.yaml`: after changing it, run `go generate ./...` in `apps/admin` and `npm run gen:api` in `apps/admin/ui/app`. CI fails when the generated types are out of date, and a Go test fails when a route and the spec disagree.

## Alerts

ArgoCD deploys the Prometheus Operator, Prometheus and Alertmanager into the namespace `monitoring` (`deploy/monitoring`, HAMSP-89). Only the platform's own alert rules run there for now: metrics of every service, Strimzi, CNPG and the cluster come with HAMSP-61.

| Alert | Fires when |
|---|---|
| `ServiceAccountCredentialDrift` | The admin app found a credential of `admin-app` or `iam-admin` it did not expect (a personal access token, a foreign or second key, a key valid for more than 30 days). Resolves when the credential is gone. |
| `ServiceAccountCredentialCheckFailing` | The admin app could not check an account for 15 minutes. |
| `AdminMetricsDown` | Prometheus has not scraped the admin app for 10 minutes; the drift alert cannot fire without it. |

The rules are `rules/*.rules.yaml` in the plain Prometheus format, each with a promtool test next to it; the chart turns every file into a `PrometheusRule`. Alertmanager's route is `alertmanager.yaml`: every alert goes to one receiver, `owner`, a Slack channel. CI builds every overlay and chart, tests the rules and checks the route (`.github/workflows/manifests-tests.yml`).

The webhook URLs stay out of Git. On kind they are in `.env` at the root of the repository (git-ignored; the keys are in `.env.example`) and in the Secret `monitoring/alert-slack` (ADR-0015 allows this on kind until External Secrets runs there):

| Key in `.env` | Key in the Secret | Channel | Used by |
|---|---|---|---|
| `ALERT_SLACK_WEBHOOK_URL` | `webhook_url` | `#alerts` | Alertmanager's receiver `owner` |
| `ALERT_SLACK_TEST_WEBHOOK_URL` | `test_webhook_url` | `#alerts-test` | the delivery test |

Create a Slack app at https://api.slack.com/apps with only the `incoming-webhook` scope and add one webhook per channel under **Incoming Webhooks**. Put both URLs in `.env`. `create-cluster.sh` writes them into the Secret. After changing `.env` on a running cluster, write them again; Alertmanager picks up the new URL within a minute, with no restart:

```bash
./prototype/slack-secrets.sh
```

A variable in the environment wins over `.env`. The delivery test (`.github/monitoring/slack-delivery.sh`) sends a test alert through Alertmanager to `#alerts-test` and checks that Slack accepted the firing and the resolved message. Every CI run ends with it (`.github/workflows/ci-report.yml`): it waits for the other workflows of the commit and sends their job results as the test alert, using the repository secret `ALERT_SLACK_TEST_WEBHOOK_URL`. Locally it reads `.env`:

```bash
.github/monitoring/slack-delivery.sh
```

Without the Secret Alertmanager still runs and shows the alerts, but its log says it cannot send them. To see the alerts and the scrape targets:

```bash
kubectl -n monitoring port-forward svc/monitoring-prometheus 9090
```

```bash
kubectl -n monitoring port-forward svc/monitoring-alertmanager 9093
```

Then open http://localhost:9090/alerts and http://localhost:9093.

## ExampleApp API

| Request | Answer |
|---|---|
| `POST /items` `{"name": "..."}` | 201 and the item. A `tenant_id` in the body is ignored. |
| `GET /items` | 200 `{"items": [...]}` of the caller's tenant only |
| `GET /items/{id}` | 200, or 404 if it does not exist or belongs to another tenant |
| `PUT /items/{id}` `{"name": "..."}` | 200, or 404 as above |
| `DELETE /items/{id}` | 204, or 404 as above |

Headers between the Gateway and services: [docs/contracts/gateway-headers.md](../docs/contracts/gateway-headers.md).
