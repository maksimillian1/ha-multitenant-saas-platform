# ADR-0015: Business apps declare what they need in a PlatformApp resource, served by a platform operator

Date: 2026-12-15

## Status

Accepted (HAMSP-144, 2026-12-15)

Decided in HAMSP-144, part of HAMSP-143. Supersedes items 3, 4 and 9 of [ADR-0013](0013-business-app-integration.md); its other items stay. Keeps [ADR-0002](0002-data-isolation-strategy.md) (RLS in the shared database), the [header contract](../contracts/gateway-headers.md), [ADR-0012](0012-tenant-provisioning-lifecycle.md) (Tenant Management owns tenants) and [ADR-0014](0014-secrets-external-secrets-aws-secrets-manager.md) (secrets stay out of Git). The contract for app authors is [platform-app.md](../contracts/platform-app.md).

## Context

ADR-0013 connects a business app through a registry in this repository and a library Helm chart, and leaves an operator of our own for later (its item 9). The first real app showed what that costs:

* The platform repository had to name the app: its database roles in `deploy/database`, its Zitadel client in `bootstrap-tenants.sh`, its tests and its feature file. Every new app would add more of the same.
* Some of what an app needs cannot be expressed with existing CRDs: a Zitadel client created on deploy, a bucket with its own user. ADR-0013 names exactly this as a reason to build the operator.
* What was left went into a script the app ran by hand (`apply.sh`), against C-04.

The owner's rule for the platform: it knows the contract, never the apps. Only the consumer knows about the platform.

## Decision

1. **One resource per app.** An app puts one `PlatformApp` (`hamsp.io/v1alpha1`) into its own chart, in its own namespace. It is named `app`, so a namespace holds at most one, and the operator derives every name it creates from the namespace. The spec has optional sections; each asks the platform for one thing (a host and routes, a database, a sign-in client, a bucket). The fields and the Secrets an app gets back are the [contract](../contracts/platform-app.md).

2. **A platform operator serves it.** `apps/platform-operator` watches `PlatformApp` resources and creates, in the platform's systems, what the spec asks for: the network policy and routes, the database and its roles, the Zitadel client, the bucket and its user. It writes the credentials as Secrets into the app's namespace and reports progress in `status.conditions`. It is built on controller-runtime: an operator needs watches, a cache, leader election and status conditions, which `apps/tenants` does not (it makes one-shot calls over plain HTTP and keeps it that way).

3. **Isolation is the operator's, not the spec's.** The API server checks the spec (CEL rules in the CRD). The operator never takes a name, a namespace or a domain from the spec: names come from the namespace, a host is refused if another app holds it, a redirect URI is built only on the app's own host. An app cannot write a network policy or an HTTPRoute itself (item 4).

4. **Apps are deployed from an environment repository.** The list of apps, one entry per app with its repository, path, revision and namespace, lives in a separate repository. This repository keeps one generic ApplicationSet that reads it and names no app, and an AppProject template that allows each app only its namespace and a list of resource kinds, without network policies, HTTPRoutes or cluster-scoped resources. Connecting an app is a pull request to the environment repository. This replaces the registry of ADR-0013, item 3.

5. **Data stays when the resource goes.** Deleting a `PlatformApp` removes its access, routes and clients, but keeps its database and bucket. A reinstall into the same namespace gets the same data back. Deleting the data for good is a manual step by the platform owner.

6. **No library chart.** The app's own chart holds its workloads and the `PlatformApp`; it does not render CNPG, Strimzi or Zitadel resources. This replaces ADR-0013, item 4.

7. **Credentials the operator generates stay in the cluster.** Database and bucket passwords are created by the operator and live only in Secrets of the app's namespace; they are never in Git, in `status`, in events or in logs. ADR-0014 still governs the secrets that come from outside the cluster, such as the operator's own Zitadel key.

## Security analysis

What can go wrong once a resource written by an app team drives an operator with wide rights, and what closes it. Sub-issues are those of HAMSP-143.

| # | Threat | Closed by |
|---|---|---|
| 1 | **The operator's rights.** It can create database roles, Zitadel clients, MinIO users and Secrets in other namespaces; whoever takes it over takes all of that. | One account per system with only the rights its step needs: a Postgres role with `CREATEROLE` and no superuser (HAMSP-146), a Zitadel machine user limited to the platform's project (HAMSP-147), a MinIO user limited to admin of users and buckets (HAMSP-148). Kubernetes rights grow one step at a time; the skeleton has none on Secrets (HAMSP-144, AC-6). |
| 2 | **A foreign host.** An app claims another app's host and takes its traffic. | The operator refuses a host held by another `PlatformApp` and reports it in `status` (HAMSP-145). |
| 3 | **A foreign redirect URI.** An app registers a sign-in redirect to a domain it does not own and collects codes from users of the platform's Zitadel. | Redirect URIs are built only from the app's own host plus declared paths (HAMSP-147). |
| 4 | **Another app's database or bucket.** An app names a database, role or bucket that belongs to another app. | The spec has no such names; the operator derives them from the namespace (HAMSP-146, HAMSP-148). One `PlatformApp` per namespace (HAMSP-144, AC-4). |
| 5 | **Name reuse.** A new app in a namespace that held another app gets its data. | Accepted risk: data is kept on purpose (Decision, item 5), and namespaces are given out through the environment repository, which the platform owner reviews (HAMSP-149). |
| 6 | **The owner role in runtime pods.** The role that owns the tables, and so is not bound by RLS policies it can change, leaks into the app's serving pods. | Two Secrets: the owner one goes only to the migration Job, the app one to the workloads; the app role has `NOBYPASSRLS` and owns nothing (HAMSP-146). |
| 7 | **Secrets in `status`, events or logs.** | The operator never writes a credential outside a Secret; tested in each step that creates one (HAMSP-146 to HAMSP-148). |
| 8 | **The app's chart goes around the operator.** It writes its own network policy, HTTPRoute, a `PlatformApp` in another namespace, or a cluster-scoped resource. | The AppProject allows only the app's namespace and a list of kinds without these (HAMSP-149); the network policy and HTTPRoute come only from the operator (HAMSP-145). |
| 9 | **A `PlatformApp` outside an app namespace.** Someone places one in a platform namespace and gets its database or routes. | The operator serves only namespaces that the environment repository created and labelled as app namespaces (HAMSP-149). |
| 10 | **Resource abuse.** Many apps, databases, buckets or large requests. | One `PlatformApp` per namespace (AC-4); namespaces only through reviewed pull requests (HAMSP-149). Quotas per app namespace are left for later: accepted risk while the platform owner is the only one who connects apps. |
| 11 | **The operator's Zitadel credentials.** A key stolen from the cluster lets anyone create clients. | The key is a Secret delivered as ADR-0014 decides, for a machine user limited to the platform's project; its rotation follows the platform's key rotation (HAMSP-147). |
| 12 | **An app's own data paths.** Caches, files or jobs that RLS does not see leak data between tenants. | Not the operator's to close. The isolation checks T-01, T-04 and T-12 run against every connected app (HAMSP-149), as ADR-0013, item 7, requires. |
| 13 | **The operator is down.** | New apps and changes wait; running apps keep their Secrets, routes and policies. Accepted. |

## Consequences

**Good:**

* The platform repository names no app. An app is connected by its own chart and one entry in the environment repository.
* What used to be manual (database roles, a Zitadel client, a bucket, secrets) is reconciled and reported in `status`.
* The platform can change CNPG, Zitadel or MinIO without touching any app: the contract is the `PlatformApp` and the Secrets, not the third-party resources.

**Bad / risks:**

* **We own an operator.** It is code with wide rights (threat 1), it needs its own tests, and its CRD is an API that apps depend on. `v1alpha1` says the API may still change; a change needs a migration path for the apps.
* **New dependencies.** controller-runtime and client-go (Apache-2.0, C-03 holds) come into the repository for this module only.
* **A second repository.** The environment repository is part of the platform's state and needs the same review as this one.
