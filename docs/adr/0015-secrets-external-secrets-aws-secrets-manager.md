# ADR-0015: Secrets live in AWS Secrets Manager and reach pods through External Secrets Operator

Date: 2026-12-08

## Status

Accepted

Decided by the owner on 2026-12-08 in HAMSP-92. Also answers HAMSP-68 (secrets out of the GitOps manifests). Keeps C-01 (AWS), C-04 (Terraform and GitOps only) and [ADR-0001](0001-system-boundaries.md), item 3 (a namespace per tenant).

## Context

The platform has no decision on where its secrets live. Today they are Kubernetes Secrets:

* dev values kept as `secrets.yaml` or `secret.yaml` next to the kind overlays in `prototype/k8s/apps`;
* values written by scripts, for example the admin app's Zitadel keys from `prototype/bootstrap-tenants.sh` (HAMSP-36);
* values created by hand, for example the Slack webhook in `monitoring/alert-slack` (HAMSP-89).

`deploy/<app>` holds what ArgoCD runs on any cluster and has no Secrets. On EKS (C-01) something has to put them into the cluster without a manual step (C-04) and without the value in Git. HAMSP-90 also needs a store that keeps the admin app's service account keys and lets them be rotated before they expire (30 days).

The secrets we have or expect: PostgreSQL and Kafka credentials, Zitadel's masterkey and service account keys, OIDC client secrets, the Slack webhook. A few dozen in each environment.

## Decision

1. **Store: AWS Secrets Manager**, one secret per value, encrypted with a customer managed KMS key of the environment. Names follow `hamsp/<env>/<namespace>/<name>`.
2. **Delivery: External Secrets Operator (ESO).** `deploy/<app>` holds an `ExternalSecret` for every Secret the app needs; ESO creates the Kubernetes Secret from Secrets Manager and refreshes it every hour. Pods keep reading ordinary Secrets as env or files; the apps do not call AWS.
3. **One `SecretStore` per namespace, no `ClusterSecretStore` for app secrets.** Each `SecretStore` authenticates with its own IAM role (EKS Pod Identity) that may read only `hamsp/<env>/<namespace>/*`. A namespace, including a tenant's `tenant-<id>`, cannot reference another namespace's secrets by writing an `ExternalSecret`.
4. **Terraform creates each secret, its KMS key and the IAM roles and policies** (C-04). It does not hold the value, and ignores later changes to it:
   * values we generate get them from their rotator (item 5);
   * third-party values, such as the Slack webhook, are set by the owner with `aws secretsmanager put-secret-value`. This is a change to data, not to the cluster.
5. **Rotation is done by the owner of the credential, not by ESO.** A rotator writes a new version to Secrets Manager, ESO picks it up at the next refresh, and the pod reloads the file or is restarted. Each rotator has an IAM role that may write only the secrets it rotates; it never reads other secrets. What rotates the Zitadel keys is decided in HAMSP-90.
6. **kind runs the same `deploy/` manifests.** The kind overlay replaces the `SecretStore`s with a local backend; which one is decided when ESO is implemented. Candidates are the Secrets Manager of AWS Emulator (HAMSP-123), if ESO can reach it, and the ESO fake provider. Dev-only values (dev passwords, the kind masterkey) may stay in `prototype/k8s`; they are not secrets of any real environment.

## Considered options

| | Pros | Cons |
|---|---|---|
| **Secrets Manager + ESO** (chosen) | Managed. Versions with `AWSCURRENT`/`AWSPREVIOUS`, rotation hooks, resource policies, replication. Pod Identity: no static credential in the cluster. `ExternalSecret` is plain YAML in Git. | About USD 0.40 per secret per month plus API calls. Ties the store to AWS, which C-01 already does. ESO is one more controller to run. |
| SSM Parameter Store + ESO | Standard parameters cost nothing; same ESO and IAM model. | 4 KB per value, no rotation hooks, lower API throughput. A switch later changes only the `SecretStore`s. |
| Secrets Store CSI driver (AWS provider) | No copy of the value as a Kubernetes Secret. | Values only as mounted files; env vars and charts that expect a Secret need its sync feature anyway. A pod cannot start while Secrets Manager is unreachable. |
| SOPS (age or KMS) in Git | Almost free; the value is versioned with the manifests. | Needs a decryption plugin in ArgoCD. Rotation is a commit by hand. Whoever may decrypt reads every secret in the file. |
| Sealed Secrets | Simple; encrypted values in Git. | The key is per cluster and has to be backed up. No rotation, no shared store for a second cluster. |
| HashiCorp Vault in the cluster | Dynamic secrets (short-lived PostgreSQL users), PKI, transit encryption. | BUSL since 2023. A stateful tier-0 system: Raft with 3 to 5 nodes, auto-unseal through KMS, snapshots, upgrades without downtime. When it is down, new pods get no secrets. Too much to run for one owner against C-02. |
| OpenBao in the cluster | As Vault, under MPL-2.0. | The same operational cost as Vault. |
| A secret store outside AWS (Cloudflare, Doppler, Infisical) | Cheap or free tiers. | The cluster needs a long-lived API token to reach it: a static "secret zero" that Pod Identity avoids on AWS. One more vendor in the trust chain and outside the region. Not every one has an ESO provider. |

Vault or OpenBao becomes worth revisiting if the platform needs dynamic database users, its own PKI for many teams, or runs outside AWS.

## Consequences

* **C-04 holds on EKS.** No Secret is created by hand in the cluster; the values live in Secrets Manager and only references are in Git.
* **Until ESO runs on kind, Secrets with real third-party values are created by hand there**, as `monitoring/alert-slack` is today (`prototype/README.md`). This is the one known exception to C-04, and it is limited to kind.
* **Cost (C-02):** about USD 0.40 per secret per month; with 30 secrets about USD 12. An hourly refresh of 30 secrets is about 22 000 API calls a month, about USD 0.11.
* **arm64 (C-06):** ESO publishes multi-arch images; the pinned tag is checked when it is installed.
* **Availability:** pods keep the last synced Secret when Secrets Manager or ESO is down; only new or changed secrets wait.
* **Who can read a secret:** anyone with `get` on Secrets in its namespace, as today, and the namespace's ESO role. Kubernetes RBAC on Secrets stays the boundary inside the cluster.
* **Work that follows:** install ESO and the per-namespace `SecretStore`s through ArgoCD, create the secrets and roles in Terraform, and move each `deploy/<app>` to `ExternalSecret`s. HAMSP-90 then moves the admin app's keys and their rotation onto this.
