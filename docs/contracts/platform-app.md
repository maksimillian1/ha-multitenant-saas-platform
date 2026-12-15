# PlatformApp

The contract between a business app and the platform ([ADR-0015](../adr/0015-platform-app-operator.md)). An app declares what it needs in one `PlatformApp` in its own namespace; the platform operator (`apps/platform-operator`) creates it and hands the app its credentials as Secrets in the same namespace. Introduced by HAMSP-144.

Examples: [`platform-app/`](platform-app/). Files named `valid-*.yaml` are accepted by the API server, `invalid-*.yaml` are rejected; the operator's tests apply all of them to the CRD.

## The resource

```yaml
apiVersion: hamsp.io/v1alpha1
kind: PlatformApp
metadata:
  name: app            # always "app": one PlatformApp per namespace
  namespace: app-crm   # the app's own namespace
spec:
  host: crm.example.com
```

| Field | Type | Rules | Meaning |
|---|---|---|---|
| `metadata.name` | string | Must be `app`. | A namespace holds at most one `PlatformApp`. The operator derives every name it creates (database, roles, bucket, client) from the namespace, never from the spec. |
| `spec.host` | string, optional | A lowercase DNS name: labels of `a-z 0-9 -`, separated by dots, at least two labels, at most 253 characters. No port, path, scheme or wildcard. | The public host the app is served on. |

An empty `spec` is valid: the app asks for nothing yet.

## Status

| Field | Meaning |
|---|---|
| `status.observedGeneration` | The `metadata.generation` the operator last handled. |
| `status.conditions[type=Ready]` | `True` when everything the spec asks for exists and its Secrets are written; `False` with a `reason` and a `message` while it is being created or when it cannot be (for example, the host belongs to another app). |

`status` never holds a credential.

## Secrets the app gets

None yet. Each section of the spec adds its Secrets here, with their keys, when it is built:

| Section | Secrets | Built in |
|---|---|---|
| Host and routes | none: a network policy, an HTTPRoute and a gateway route | HAMSP-145 |
| Database | one for the app role (through the pooler), one for the owner role (for migrations only) | HAMSP-146 |
| Sign-in | the issuer and the app's client ID | HAMSP-147 |
| Bucket | the endpoint, the bucket and its keys | HAMSP-148 |

## Rules for apps

* Put the `PlatformApp` into the app's own chart, in the app's namespace. Do not write network policies, HTTPRoutes or the platform's resources yourself: the app's AppProject does not allow them (ADR-0015, item 4).
* Read credentials only from the Secrets listed above, by name. Their values change when the platform rotates them; read them at start-up or watch them.
* Wait for `Ready=True` before relying on what the spec asked for.
* Deleting the `PlatformApp` removes access and routes but keeps the data (ADR-0015, item 5).
