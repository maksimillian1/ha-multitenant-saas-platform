# Gateway → service headers

The contract between the API Gateway (`apps/gateway`, [ADR-0004](../adr/0004-api-gateway-go-service.md)) and the services behind it (ExampleApp, Tenant Management, Metering Query Service). Introduced by HAMSP-5.

## `x-tenant-id`

| | |
|---|---|
| Value | Zitadel Organization ID of the caller, taken from the claim `urn:zitadel:iam:user:resourceowner:id` of the validated JWT (ADR-0003). |
| Set by | The API Gateway only. |
| Client value | Always dropped. The Gateway removes any `x-tenant-id` sent by the client before it validates the token, then sets the header from the claim. |
| `Authorization` | Removed by the Gateway; services never see the token. |
| Missing | The Gateway answers 401 when the token is missing, invalid or not issued for the platform API (its `aud` lacks the platform project ID); such requests never reach a service. If a service still gets a request without the header, it answers 401. |

## `x-user-id`

| | |
|---|---|
| Value | Zitadel user ID of the caller, taken from the `sub` claim of the validated JWT. A human user and a machine user both have one. |
| Set by | The API Gateway only, on every request it forwards. |
| Client value | Always dropped. The Gateway removes every header whose name starts with `x-user-` before it validates the token, then sets `x-user-id` after hop-by-hop headers are removed, so a client can neither forge it nor strip it with `Connection:`. |
| Missing | A token without a valid `sub` (1 to 64 characters of `A-Z a-z 0-9 _ -`) gets 401 at the Gateway. |

`x-user-email` and `x-user-roles` are not set. Zitadel puts the email and the project roles into an access token only when the app's Zitadel client asks for them, and whether roles come from Zitadel or from the app's own RBAC is still open (HAMSP-107). Until that is decided, an app keeps its own user profile and roles, keyed by `x-user-id` inside the tenant from `x-tenant-id`.

Rules for services:

* Take the tenant only from `x-tenant-id` and the user only from `x-user-id`. Never from the body, the path or the query.
* A user ID is unique only together with the tenant: look the user up by both.
* Do not validate the JWT again; the Gateway does not forward it.
* Put the tenant into every database transaction with `set_config('app.current_tenant_id', <tenant>, true)` (the same as `SET LOCAL`), so RLS limits every query to that tenant (ADR-0002).
* Answer 404, not 403, for a record of another tenant, so record IDs of other tenants cannot be probed (QS-01).

## Routing

The Gateway picks the service by the request's `Host`, then by the longest path prefix, and passes the path on unchanged. The route table is the union of the ConfigMaps labelled `hamsp.io/gateway-routes=true` in the `gateway` namespace, each with a JSON list of `{host, prefix, upstream}` under `routes.json`. A business app's ConfigMap is rendered from the app registry, so apps cannot write routes. A host without a route gets 404; a host and prefix listed in two ConfigMaps is left out and gets 404 too.

The headers are safe to trust only because a `CiliumNetworkPolicy` lets nothing but the Gateway's pods (`app.kubernetes.io/name: api-gateway` in namespace `gateway`) reach the service. Every service that trusts `x-tenant-id` needs such a policy.
