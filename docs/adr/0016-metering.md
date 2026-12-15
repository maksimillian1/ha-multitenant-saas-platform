# ADR-0016: Metering: a metric catalog, an `app` field, and usage written before the client gets its answer

Date: 2026-12-13

## Status

Accepted

Decided in HAMSP-9, part of HAMSP-128. Amended 2026-12-15 in HAMSP-132: the catalog lives in `apps/usage`, next to the code that enforces it, and `metric` in `event.v1.json` is a plain string (section 2). Amends [ADR-0001](0001-system-boundaries.md), item 4 (usage from the API Gateway is no longer decoupled from the HTTP path), [ADR-0004](0004-api-gateway-go-service.md) (no background retries of usage events) and [ADR-0010](0010-usage-event-contracts.md), item 2 (schemas change in place before `stable`). Keeps [ADR-0005](0005-kafka-on-strimzi.md) (UsageWriteAPI answers 2xx only after `acks=all`) and [ADR-0007](0007-usage-event-deduplication.md) (duplicates dropped by `event_id`). Feature: [`usage-metrics`](../features/usage-metrics.yaml).

## Context

Two things are called metrics here. Platform health (latency, errors, saturation) is Prometheus (HAMSP-89, `deploy/monitoring`). Per-tenant usage is metering: what a tenant consumed, read by quotas (FR-07) and by billing in v2 (FR-06). This ADR is about metering only, which is never derived from Prometheus.

Today the usage pipeline counts one metric, `api_calls`, and three things block more:

* **The metric list is a closed `enum`** in `event.v1.json` and a map in UsageWriteAPI's code. A new platform metric (traffic bytes, storage, agent tokens) or an app's own metric needs a schema change, and ADR-0010 calls merged schemas immutable.
* **An event does not say which app it belongs to.** Business apps run behind the Gateway ([ADR-0013](0013-business-app-integration.md)), and their usage cannot be told apart.
* **The Gateway loses events at the source.** Its reporter keeps events in memory after the client got its answer: it drops them past a limit, gives up after 15 minutes of retries, and loses what it holds when its pod dies. Nothing records how much was lost.

Billing must be able to trust the count, and a tenant must never pay for something that did not happen.

## Decision

### 1. One rule for every counting error: undercount only

Every place that can lose or repeat an event errs toward the client: an event is lost rather than counted twice, and a lost event is counted in a metric with an alert, so the undercount has a known size. Duplicates are already dropped by `event_id` (ADR-0007).

### 2. The metric catalog

`apps/usage/internal/core/metrics.json` lists every metric UsageWriteAPI accepts, and `metrics.schema.json` next to it is its JSON Schema. The catalog is built into UsageWriteAPI and Usage Writer, so it exists once and cannot differ from the code that checks it; [the usage event contract](../contracts/usage-event/README.md) links to it. Each entry has:

| Field | Meaning |
|---|---|
| `name` | The value of `metric` in the event. |
| `unit` | `request`, `byte`, `token`, `byte_hour`, or another unit named in the entry. |
| `kind` | `sum`: the aggregate adds `quantity`. `gauge`: the aggregate keeps the last value of the hour. `distinct`: the aggregate counts distinct values of one dimension. |
| `owner` | `platform`, or the name of the app that sends it. |
| `dimensions` | The attribute keys the aggregate keeps, such as `status_class`; every other attribute stays in the raw event only. |

**Names.** Platform metrics have no dot: `api_calls`, `transfer_bytes`. App metrics are `<app>.<name>`, where `<app>` is the app's name from its registration (ADR-0013). Both match `^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)?$`.

**The schema.** In `event.v1.json`, `metric` becomes a plain string instead of an `enum`; the catalog, not the schema, says which names exist, and `metrics.schema.json` holds the naming rule. A pattern in `event.v1.json` would read as a breaking change to `oasdiff`, though every existing name matches it. UsageWriteAPI answers 400 for a metric not in the catalog and writes nothing to Kafka. CI checks every catalog entry against `metrics.schema.json` and the naming rule.

How an app adds its own entries (a declaration in its chart) is decided in HAMSP-136. Until then the catalog holds platform metrics only.

### 3. The `app` field

`event.v1.json` gets an optional top-level `app`: the app the usage belongs to. The sender never chooses it. The Gateway sets it from the route that served the request; UsageWriteAPI sets it from the workload identity of a direct sender (HAMSP-136). A platform metric that belongs to no app has no `app`.

### 4. The API Gateway writes usage before the client gets its answer

1. **Before proxying,** the Gateway checks a circuit breaker on UsageWriteAPI. When the breaker is open, the request gets 503 and the app never sees it. A platform that cannot count does not serve.
2. **When the app's response headers arrive,** the Gateway writes the `api_calls` event to UsageWriteAPI and waits for its 202 before it passes the headers on. The status is known at that point and the client has nothing yet. The event's `duration_ms` is the time to the headers.
3. **If the write fails at that point,** after one retry with the same `event_id`, the client still gets the app's response: the app has already done the work, and an error would only make the client repeat it. The event is counted in `usage_events_lost_total`, and a non-zero rate fires an alert.
4. **The response size** is known only after the body. It is not an attribute of `api_calls` any more; it goes to the `transfer_bytes` metric, written by the same rules after the body (HAMSP-133).
5. **No queue in memory.** The Gateway keeps no unsent events; a pod that dies loses only the requests it was serving.
6. **Not limited twice.** Events from the Gateway are not subject to UsageWriteAPI's per-tenant rate limit; the Gateway already limited the request (HAMSP-54).

The breaker opens on consecutive failures or timeouts of UsageWriteAPI and closes after a successful probe. Its thresholds and the timeout of the write are set in HAMSP-133 and checked against QS-20.

### 5. Direct senders

An agent or an app that sends usage to UsageWriteAPI itself counts an event as written only after the 202, and retries with the same `event_id` until it gets one (ADR-0007 drops the repeats).

### 6. Status class in the aggregate

The raw event keeps the exact `status` attribute. Aggregates keep `status_class` (`2xx`, `3xx`, `4xx`, `5xx`) as a dimension, so billing can choose per class which requests it charges for (HAMSP-127). Whether 429 answers are written and charged is decided in HAMSP-54 and HAMSP-127.

### 7. Contracts change in place before `stable`

ADR-0010 gets the rule that [Feature stages](../process/feature-stages.md) ("Contracts") already states: while `usage-ingest`, which owns `docs/contracts/usage-event/`, is below `stable`, a schema may change in place when every participant changes in the same pull request. From `stable` on, the versioning rules of ADR-0010 apply. CI rule "Merged schemas are immutable" follows the stage (HAMSP-132). Sections 2 and 3 change `event.v1.json` in place under this rule.

### 8. Two new quality scenarios

* **QS-19, completeness:** N requests through the Gateway leave N `api_calls` events in the usage store minus the events counted as lost, and never more than N.
* **QS-20, UsageWriteAPI unavailable:** the Gateway answers 503 and the app receives no request.

Their numbers are in [requirements.md](../architecture/requirements.md).

## Considered options

| Option | Verdict |
|---|---|
| In-memory queue with retries (status quo) | Rejected. Loses events on a crash, past its limit and after 15 minutes, and the client already got its answer. |
| A spool on disk and an agent on every node (Vector, Fluent Bit) | Rejected for now. Near-zero loss, but the Gateway becomes stateful or gets a new component per node, and the channel of ADR-0010 changes. |
| Pre-aggregation in the Gateway: sums per window | Rejected. Still a buffer that loses a window on a crash, and the raw event per request is gone. |
| The Gateway produces to Kafka directly | Rejected. The producer's buffer is in memory too, so it loses as much, and the ACLs of HAMSP-31 and the trust model of UsageWriteAPI would change. |
| Synchronous write, the request still served when UsageWriteAPI is down | Rejected. Every outage becomes uncounted traffic. |
| **Synchronous write, 503 before proxying when UsageWriteAPI is down** | **Chosen.** Loss only for requests in flight; nothing is served that cannot be counted. |
| Write after the whole response body | Rejected. A large body reaches the client before the write, so the client has its answer before the event is safe. |
| A closed `enum` and a new schema version per metric | Rejected. Every metric would be a three-PR migration under ADR-0010. |

## Consequences

* **UsageWriteAPI and Kafka are on the path of every API request.** When either is down, the API answers 503. UsageWriteAPI runs at least 3 replicas across zones with a PodDisruptionBudget; QS-10 holds for its rollouts too; a Kafka leader election (QS-17) delays API requests, not only usage. Usage Writer and the usage store stay behind Kafka: their outage does not touch the API (QS-09).
* **Every API request waits for one more call:** UsageWriteAPI and `acks=all`, a few milliseconds, at most the QS-07 latency of UsageWriteAPI. Load does not change: Sizing already counts one event per request.
* **The Gateway gets simpler:** the queue, its limit and the 15-minute retries go; a breaker and a lost-events counter come.
* **Tests of the old behaviour are replaced.** The end-to-end test that the API keeps serving while UsageWriteAPI is down, and the check that `api_calls` carries `response_bytes`, contradict this ADR and are replaced in HAMSP-133.
* **New metrics need no schema change**, only a catalog entry, reviewed like any contract change.
* **The aggregate gets dimensions:** `app` and `status_class` next to tenant and metric (HAMSP-134). The current `usage_hourly` stays until its readers move, because migrations below `stable` are additive.
