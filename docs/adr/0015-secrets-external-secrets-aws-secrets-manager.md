# ADR-0015: Secrets in AWS Secrets Manager, delivered by External Secrets Operator

Date: 2026-12-08

## Status

Accepted (HAMSP-92; also closes HAMSP-68)

## Context

Today secrets are Kubernetes Secrets created by scripts or by hand. On EKS they must reach the cluster without a manual step and without the value in Git (C-04).

## Decision

1. Values live in AWS Secrets Manager, named `hamsp/<env>/<namespace>/<name>`.
2. External Secrets Operator (ESO) turns them into Kubernetes Secrets. `deploy/<app>` holds only `ExternalSecret`s; apps read ordinary Secrets and never call AWS.
3. Each namespace has its own `SecretStore` with an IAM role (Pod Identity) limited to `hamsp/<env>/<namespace>/*`, so a tenant namespace cannot read another namespace's secrets.
4. Terraform creates the secrets, KMS keys and roles, not the values. A generated value is written by its rotator; a third-party one, such as the Slack webhook, by the owner.
5. On kind, Secrets with real third-party values are created by hand until ESO runs there.

## Rejected

* Vault or OpenBao in the cluster: a stateful tier-0 system, too much to run for one owner.
* SOPS, Sealed Secrets: rotation is a manual commit.
* Stores outside AWS (Cloudflare, Doppler): the cluster needs a long-lived token to reach them.

## Consequences

About USD 0.40 per secret a month, roughly USD 12 for 30 secrets. When AWS or ESO is down, pods keep the last synced Secret.
