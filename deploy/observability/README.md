# MMX observability (feedback + client errors)

Slice S3 of M-787. The report-issue loop files every in-app report as a `feedback`
row and (when a Feedback project is configured) a `triage` card; this directory is
the scrape config and the board that make those reports visible without asking the
Owner for a screenshot.

Shipped in the repo:

| Path | What it is |
|---|---|
| `prometheus/multica-mmx.scrape.yml` | `multica-mmx` scrape job for the MMX backend's `METRICS_ADDR` listener. |
| `grafana/dashboards/mmx-feedback.json` | "MMX feedback & client errors" board: reports by type/severity/host/kind, untriaged count, age of the oldest untriaged, API client-error rate. |

## Ops change on the host (not done by the repo)

MMX metrics are **not scraped today** — the host Prometheus config only has the
hydra jobs. The following is an operator step on dsh-x:

1. **Give the MMX backend a metrics listener.** It is off unless `METRICS_ADDR` is
   set; `/metrics` is never served on the public API port.

   ```bash
   # bare run / systemd unit environment
   METRICS_ADDR=127.0.0.1:9100

   # container: publish only to loopback, keep the internal port explicit
   docker run -p 127.0.0.1:9100:9100 -e METRICS_ADDR=0.0.0.0:9100 … multica_backend_1
   ```

   `127.0.0.1:9100` is the recommended host address because Prometheus already owns
   `9090` on dsh-x. Never bind this listener to a public interface.

2. **Merge the scrape job.** Copy the `multica-mmx` job from
   `prometheus/multica-mmx.scrape.yml` into the host `scrape_configs` (adjust the
   target if `METRICS_ADDR` differs), then:

   ```bash
   promtool check config /etc/prometheus/prometheus.yml
   systemctl reload prometheus        # SIGHUP: no restart, no scrape gap
   ```

3. **Import the board.** Grafana → Dashboards → New → Import → upload
   `grafana/dashboards/mmx-feedback.json`, pick the Prometheus data source when
   prompted (the board has a `datasource` variable, so no re-export is needed).
   Suggested folder: `MMX`.

The browser never talks to Grafana or Prometheus. The in-app report button writes
to `POST /api/feedback`; only the server-side listener is scraped.

## Metrics the board uses

| Metric | Source | Meaning |
|---|---|---|
| `multica_feedback_submitted_total{kind,platform,type,severity,host}` | counter, incremented on every accepted report | Reports by tracer type (`mmx`/`workflow`/`mcp`/`other`), optional severity (`low`…`critical`), and the client shell that filed it (`dsh`/`portal`/`vscode`/`code-server`/`desktop`/`browser`/`agent`). `kind` and `platform` predate the tracer, so older dashboards keep working. |
| `multica_feedback_untriaged` | gauge, read from `feedback` at scrape time | Reports still in status `new`. |
| `multica_feedback_oldest_untriaged_seconds` | gauge, read from `feedback` at scrape time | Age of the oldest untriaged report; `0` when the queue is empty. |
| `multica_http_requests_total{method,route,status}` | counter, HTTP middleware | Backs the client-error-rate panel: 4xx+5xx share of API responses. |

Label values are closed enums normalized in `server/internal/metrics`
(`NormalizeFeedbackType` / `NormalizeFeedbackSeverity` / `NormalizeFeedbackHost`);
anything unrecognized collapses to `unset`, so no free text, user id, workspace id
or message content ever reaches a label. A report that omits the fields (legacy
client) still lands on `unset` rather than being dropped.

If the triage gauges are missing from a scrape, the database read timed out or
failed — the collector emits nothing rather than a stale `0`, because `0` would
read as "queue empty". Check the server log for
`feedback triage state scrape failed`.

## Logs

The server already logs each accepted report at info level with the same bounded
dimensions, so the Loki copy (shipped through the running otel collector) is
filterable without a query on the feedback table:

```logql
{service_name="multica-mmx"} |= "feedback submitted"
  | json | line_format "{{.type}}/{{.severity}}/{{.host}} {{.feedback_id}}"
```

The message text and the screenshot stay in the database and on disk
(`/mnt/storage/mmx-feedback`, slice S2) — never in a metric or a log line.

## Verifying a fresh install

```bash
# 1. the listener answers and the feedback families are present
curl -s http://127.0.0.1:9100/metrics | grep -E '^multica_feedback_'

# 2. submit a report from the app (rail-bottom button), then within one scrape
#    interval (30s) confirm the counter moved and the untriaged gauge is >= 1
curl -s 'http://127.0.0.1:9090/api/v1/query?query=multica_feedback_submitted_total' | jq .
curl -s 'http://127.0.0.1:9090/api/v1/query?query=multica_feedback_untriaged' | jq .

# 3. open the board: the report shows in "Reports by type" and "Untriaged reports"
```

A triage card leaving `triage` sets the report to `triaged` (slice S1), so the
untriaged count drops on the next scrape without a restart.
