# Dashboards

A dashboard is a page of charts built from the metrics in the hub's store: the built-in VM and node usage
([Telemetry](telemetry.md)) and whatever your apps send to their VM's local endpoint
([guest.md](guest.md#sending-telemetry-from-apps)). Open *Dashboards* in the web app's navigation. Telemetry must be on;
while it is off, dashboards can still be created and edited, but their panels say that telemetry is off (the query and
metric-name endpoints answer 404 `telemetry is off`).

## Who sees and edits a dashboard

A dashboard belongs to an account and is visible to everyone in it whose role allows `telemetry:dashboard:read`
(every built-in role). Members and admins create, edit, delete and tag the account's dashboards; viewers only see
them. To restrict that, use a custom role, for example one that allows `telemetry:dashboard:edit` only where
`obs:CreatedBy` is `${obs:UserId}` ([Permissions](permissions.md#conditions)). There are no private dashboards: to keep
a dashboard to a few people, put it in an account only they are bound in.

## Whose data a panel shows

A dashboard holds queries, not data. Every panel runs as the person viewing it, and the hub restricts each query to
the series of the account's VMs and nodes that person may read: VMs they hold `compute:vm:metrics` on and nodes they
hold `compute:node:metrics` on. Members see all VMs of the account; node series need an admin or a custom role. A viewer
sees empty panels. Series of deleted VMs and of other accounts are never included.

The restriction is applied by the store to every series selector in the query, so query text such as
`{__name__=~".+"}`, `label_replace`, subqueries or `absent()` cannot widen it. The metric-name suggestions in the
editor are restricted the same way. So when Alice and Carol open the same dashboard, each sees the panels with the data
they may read.

## Panels

Each panel has a title, a MetricsQL query (a superset of PromQL), a type, a unit and a width.

- **Time series**: one line per series over the selected range. Hovering one chart shows the same moment on every
  chart; drag across a chart to zoom all of them, double-click to reset. Click a legend entry to hide its line.
- **Stat**: the latest value at the end of the range. If the query returns several series, the panel shows the first
  one and says how many more there are; wrap the query in `sum(...)` for a total.
- **Unit**: none, percent (values 0–100), bytes, bytes/s, seconds or requests/s; it formats axis and values.
- **Width**: half or full. On narrow screens every panel is full width.

The range presets are 1 hour, 6 hours, 24 hours and 7 days; an unzoomed range moves with the current time and
refreshes every 30 seconds. In the editor, type part of a metric name for suggestions, and choose *Run* (or press
Ctrl+Enter) for a preview before you apply the panel. Reorder panels with the arrow buttons.

Series are labelled by their VM name (`observatory_vm_name`) and their remaining labels. Metric names follow the
Prometheus conventions of the store: the OpenTelemetry metric `system.cpu.time` becomes
`system_cpu_time_seconds_total`, an app counter `orders` with unit `1` becomes `orders_total`.

## Examples

CPU cores in use per VM (works without custom metrics, and is the example a new dashboard offers):

```
sum(rate(system_cpu_time_seconds_total{state!="idle"}[5m])) by (observatory_vm_name)
```

Memory in use per VM, unit bytes:

```
sum(system_memory_usage_bytes{state="used"}) by (observatory_vm_name)
```

Orders per second by status from an app counter, unit requests/s:

```
sum by (status) (rate(orders_total[5m]))
```

95th percentile latency from an app histogram, unit seconds:

```
histogram_quantile(0.95, sum by (le) (rate(http_request_duration_seconds_bucket[5m])))
```

The same per VM, as a stat panel with the slowest VM first:

```
sort_desc(histogram_quantile(0.95, sum by (le, observatory_vm_name) (rate(http_request_duration_seconds_bucket[5m]))))
```

## Limits

| Limit | Value |
|---|---|
| Dashboards per account | 50 |
| Panels per dashboard | 20 |
| Name and panel title | 100 characters |
| Query | 4 KiB |
| Range | 31 days |
| Points per series | 11 000; the hub raises the step to fit |
| Query time | 30 seconds |
| Queries | 10 per second per person, bursts of 40 (enough for a full dashboard at once) |

Two people editing the same dashboard do not overwrite each other: if it changed since you opened the editor, saving
fails with "changed elsewhere" and you reload to see the other version. Creating, changing and deleting dashboards is
recorded in the audit log (`dashboard:create`, `dashboard:update`, `dashboard:tag`, `dashboard:delete`).

## API

| Method and path | Purpose |
|---|---|
| `GET /api/accounts/{account}/dashboards` | dashboards you can see, each with `canEdit` and `canDelete` |
| `POST /api/accounts/{account}/dashboards` | create: `{name, panels, tags?}` |
| `GET`, `PUT`, `DELETE /api/accounts/{account}/dashboards/{id}` | read, update (send the `updatedAt` you read; a stale one gives 409), delete |
| `PUT /api/accounts/{account}/dashboards/{id}/tags` | replace the tags |
| `POST /api/accounts/{account}/dashboards/query` | `{query, from, to, step?}` for a range or `{query, time?}` for one instant |
| `GET /api/accounts/{account}/dashboards/metric-names?match=` | metric names you can see, optionally limited by a series selector |
