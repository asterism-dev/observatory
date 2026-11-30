# Grafana

A Grafana you run can read the telemetry of an account ([Telemetry](telemetry.md)) through two read-only endpoints of
the hub: `/grafana/prometheus` (metrics) and `/grafana/logs` (logs). Access uses an account token, not a login.

## Create a token

In the web app, open *Account settings*, *Telemetry*, and choose *Create token*. The token starts with `obs_grafana_`
and is shown once; the hub stores only a hash. An account has at most 20 active tokens, with unique names.

Creating a token needs `telemetry:token:create` in the account, which account admins (and so org owners and admins)
have ([Permissions](permissions.md)). Platform admin status grants nothing here, and there are no platform-wide
tokens.

## Prometheus datasource

In Grafana, add a *Prometheus* datasource:

- URL: `<hub>/grafana/prometheus`
- Custom HTTP header: `Authorization` with value `Bearer <token>`

`<hub>` is the public address of your hub. Use server-side access (Grafana's default *Server*
mode): the hub sends no CORS headers, so browser access cannot reach it. Queries, `query_range`, series, label and build info calls work. The
metadata endpoint answers with an empty result.

## VictoriaLogs datasource

Install the plugin `victoriametrics-logs-datasource` in Grafana and add a datasource:

- URL: `<hub>/grafana/logs`
- Custom HTTP header: `Authorization` with value `Bearer <token>`

As with Prometheus, the datasource must use server-side access.

## What a token sees

The metrics and logs of the account's current VMs its creator holds `compute:vm:metrics` on, and of the account's
nodes its creator holds `compute:node:metrics` on, decided anew with every request. Deleted VMs, build logs and other
accounts are not included: the hub adds this filter to every query and drops any filter the client sends to change it.

## Lifecycle

Revoke a token in *Telemetry* settings; it stops working immediately. When its creator leaves or is removed from the
org, the hub revokes the creator's tokens at once. A token also dies when its creator loses `telemetry:token:create` in
the account, for example through a removed binding or a deny rule. That is checked
on every use against an access state that may be up to 60 seconds old, so such a change takes effect on the token's
next use after that; the hub then revokes the token and answers 401. A conditional rule never revokes it: when the
creator holds the action only under conditions, such as an `obs:SourceIp` range, or a conditional deny applies, the
conditions are evaluated against the Grafana request that runs the check, and a request they refuse gets 401 while
the token stays.

## Limits

- 20 requests per second per token, with bursts of 100 (else 429).
- At most 20 concurrent requests per token, of which at most 5 live tails (else 429).
- Queries run for at most 60 seconds.
- A live tail ends after 15 minutes at most. If no data has arrived yet when a tail is quiet too long or is revoked,
  it ends with a 502; once rows are streaming, the connection simply closes.
- Request bodies up to 1 MiB.
- Only the query endpoints are available; everything else answers 404, and LogsQL constructs that could widen a query
  answer 400.
