#!/usr/bin/env python3
"""Generates the provisioned Grafana dashboards: FinCore overview and FinCore SLOs.

Dashboards are code: edit this file, run it, commit both. Every query here
is checked against a live Prometheus by devops/scripts/monitoring-check.sh.
"""
import json
import pathlib

DS = {"type": "prometheus", "uid": "prometheus"}
API = 'job="fincore-api"'
panels, y = [], 0


def row(title):
    global y
    panels.append({"type": "row", "title": title, "collapsed": False, "gridPos": {"h": 1, "w": 24, "x": 0, "y": y}, "panels": []})
    y += 1


def ts(title, targets, unit="short", w=8, h=8, x=0, desc=""):
    panels.append({
        "type": "timeseries", "title": title, "description": desc, "datasource": DS,
        "gridPos": {"h": h, "w": w, "x": x, "y": y},
        "targets": [{"refId": chr(65 + i), "expr": e, "legendFormat": l} for i, (e, l) in enumerate(targets)],
        "fieldConfig": {"defaults": {"unit": unit, "custom": {"fillOpacity": 10}}, "overrides": []},
        "options": {"legend": {"displayMode": "list", "placement": "bottom"}, "tooltip": {"mode": "multi"}},
    })


def stat(title, expr, x, w=4, unit="none", mappings=None, thresholds=None, legend="", text_mode="auto", desc=""):
    panels.append({
        "type": "stat", "title": title, "description": desc, "datasource": DS,
        "gridPos": {"h": 4, "w": w, "x": x, "y": y},
        "targets": [{"refId": "A", "expr": expr, "legendFormat": legend, "instant": True}],
        "fieldConfig": {"defaults": {
            "unit": unit, "mappings": mappings or [],
            "thresholds": {"mode": "absolute", "steps": thresholds or [{"color": "green", "value": None}]},
        }, "overrides": []},
        "options": {"colorMode": "background", "graphMode": "none", "textMode": text_mode, "reduceOptions": {"calcs": ["lastNotNull"]}},
    })


def updown(v):
    return [{"type": "value", "options": {"1": {"text": v[1], "color": "green"}, "0": {"text": v[0], "color": "red"}}}]


row("Health")
stat("Books", "fincore_reconcile_ok", 0, mappings=updown(("UNBALANCED", "Balanced")),
     thresholds=[{"color": "red", "value": None}, {"color": "green", "value": 1}],
     desc="Last periodic reconciliation (worker, every RECONCILE_INTERVAL). Red means money may be wrong: FinCoreBooksUnbalanced.")
stat("Last reconciliation", "time() - fincore_reconcile_last_success_timestamp_seconds", 4, unit="s",
     thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 600}, {"color": "red", "value": 900}])
stat("API", f'up{{{API}}}', 8, mappings=updown(("DOWN", "UP")), thresholds=[{"color": "red", "value": None}, {"color": "green", "value": 1}])
stat("Worker", 'up{job="fincore-worker"}', 12, mappings=updown(("DOWN", "UP")), thresholds=[{"color": "red", "value": None}, {"color": "green", "value": 1}])
stat("Firing alerts", 'count(ALERTS{alertstate="firing"}) or vector(0)', 16,
     thresholds=[{"color": "green", "value": None}, {"color": "red", "value": 1}])
stat("Version", "fincore_build_info", 20, legend="{{component}} {{version}}", text_mode="name")
y += 4

row("Traffic and errors")
ts("Requests per second by route", [(f'sum by (route) (rate(fincore_http_requests_total{{{API}}}[1m]))', "{{route}}")], "reqps")
ts("Responses by status", [(f'sum by (status) (rate(fincore_http_requests_total{{{API}}}[1m]))', "{{status}}")], "reqps", x=8)
ts("5xx ratio (5m)", [(f'job:fincore_http_5xx:ratio_rate5m{{{API}}}', "5xx ratio")], "percentunit", x=16,
   desc="FinCoreHigh5xxRate fires above 1% for 5 minutes.")
y += 8

row("Latency")
ts("API latency", [(f'histogram_quantile({q}, sum by (le) (rate(fincore_http_request_duration_seconds_bucket{{{API}}}[5m])))', f"p{int(q*100)}")
                   for q in (0.5, 0.95, 0.99)], "s",
   desc="Baseline p99 ~3 ms; knee ~20 ms at 1,300 req/s (docs/performance). FinCoreHighLatency: p99 > 250 ms for 10 min.")
ts("p99 by route", [(f'histogram_quantile(0.99, sum by (le, route) (rate(fincore_http_request_duration_seconds_bucket{{{API}}}[5m])))', "{{route}}")], "s", x=8)
ts("In-flight requests", [(f'fincore_http_requests_in_flight{{{API}}}', "in flight"),
                          (f'fincore_notification_streams{{{API}}}', "of which notification streams")], x=16,
   desc="Open notification streams (Server-Sent Events) are long-lived requests; they are excluded from the latency histogram.")
y += 8

row("Money")
ts("Payments by outcome", [(f'sum by (status) (rate(fincore_http_requests_total{{{API},method="POST",route="/api/v1/payments"}}[1m]))', "{{status}}")], "reqps", w=12,
   desc="201 created (incl. replays), 422 business rule (insufficient funds...), 409 key reuse, 429 rate limited, 503 busy/unavailable.")
ts("Top-ups by outcome", [(f'sum by (status) (rate(fincore_http_requests_total{{{API},method="POST",route="/api/v1/accounts/{{accountID}}/topups"}}[1m]))', "{{status}}")], "reqps", w=12, x=12)
y += 8

row("Database")
ts("API connection pool", [(f'fincore_db_pool_acquired_conns{{{API}}}', "in use"), (f'fincore_db_pool_idle_conns{{{API}}}', "idle"),
                           (f'fincore_db_pool_max_conns{{{API}}}', "max")], w=12)
ts("Time waiting for a connection", [(f'rate(fincore_db_pool_acquire_wait_seconds_total{{{API}}}[1m])', "seconds waited per second")], "s", w=12, x=12,
   desc="Rises when DB_MAX_CONNS is too small for the load. FinCoreDBPoolSaturated above 0.5 s/s for 10 min.")
y += 8

row("Outbox and notifications")
ts("Pending events", [("fincore_outbox_pending_events", "pending"), ("fincore_outbox_failing_events", "failing")], w=8)
ts("Oldest pending event", [("fincore_outbox_oldest_pending_age_seconds", "age")], "s", w=8, x=8,
   desc="Notification lag. FinCoreOutboxLagging > 60 s, FinCoreOutboxStuck > 10 min.")
ts("Events handled", [("sum by (event_type, result) (rate(fincore_outbox_events_handled_total[1m]))", "{{event_type}} {{result}}")], "ops", w=8, x=16)
y += 8

row("Webhooks")
ts("Deliveries", [("fincore_webhook_pending_deliveries", "pending (incl. waiting to retry)"),
                  ("fincore_webhook_overdue_deliveries", "overdue (senders stuck)")], w=8,
   desc="Overdue > 0 for 10 min: FinCoreWebhooksStuck. Pending alone is normal while receivers are down.")
ts("Attempts", [("sum by (result) (rate(fincore_webhook_deliveries_total[1m]))", "{{result}}")], "ops", w=8, x=8,
   desc="Most attempts failing for 30 min: FinCoreWebhookErrorsHigh.")
ts("Attempt duration p95", [("histogram_quantile(0.95, sum by (le) (rate(fincore_webhook_attempt_duration_seconds_bucket[5m])))", "p95")],
   "s", w=8, x=16, desc="Includes the receiver's answer; capped by the 10 s timeout.")

row("Email")
ts("Messages", [("fincore_email_pending_messages", "pending (incl. waiting to retry)"),
                ("fincore_email_overdue_messages", "overdue (senders stuck)")], w=8,
   desc="Overdue > 0 for 10 min: FinCoreEmailsStuck. Receipts and security emails (ADR 0017).")
ts("Attempts", [("sum by (result) (rate(fincore_email_messages_total[1m]))", "{{result}}")], "ops", w=8, x=8,
   desc="Most attempts failing for 30 min: FinCoreEmailErrorsHigh. The relay is ours, so failures are too.")
ts("SMTP conversation p95", [("histogram_quantile(0.95, sum by (le) (rate(fincore_email_attempt_duration_seconds_bucket[5m])))", "p95")],
   "s", w=8, x=16, desc="One message, connect to QUIT; capped by the 30 s deadline.")

row("Payment events (NATS)")
ts("Waiting to be published", [("fincore_stream_pending_messages", "pending"),
                               ("fincore_stream_oldest_pending_seconds", "oldest (s)")], w=8,
   desc="Oldest over 5 min for 5 min: FinCoreStreamLagging. Events wait in stream_messages while NATS is down (ADR 0018).")
ts("Publishes", [("sum by (result) (rate(fincore_stream_publish_total[1m]))", "{{result}}"),
                 ("fincore_stream_connected", "connected")], "ops", w=8, x=8)
ts("Live scoring", [("sum by (result) (rate(fincore_ai_live_events_total[1m]))", "{{result}}"),
                    ("fincore_ai_live_pending_events", "waiting in NATS")], w=8, x=16,
   desc="AI service, from NATS: clean, flagged, duplicate, invalid, error (retried). FinCoreLiveScoringDown / Behind.")

row("Security")
ts("Requests refused by rate limits", [("sum by (limit) (rate(fincore_rate_limited_total[1m]))", "{{limit}}")], "reqps", w=12,
   desc="auth_failure (bad tokens per IP), login_account (password attempts per account), login_ip (password attempts per IP, before hashing), user, money_write. ADR 0006/0008.")
ts("401 Unauthenticated", [(f'sum by (route) (rate(fincore_http_requests_total{{{API},status="401"}}[1m]))', "{{route}}")], "reqps", w=12, x=12)
y += 8

row("Runtime")
ts("Memory (resident)", [("process_resident_memory_bytes{job=~\"fincore-.*\"}", "{{job}}")], "bytes", w=12)
ts("Goroutines", [("go_goroutines{job=~\"fincore-.*\"}", "{{job}}")], w=12, x=12)
y += 8

def write(uid, title, filename):
    global panels, y
    dash = {
        "uid": uid, "title": title, "tags": ["fincore"],
        "schemaVersion": 39, "version": 1, "editable": False, "graphTooltip": 1,
        "time": {"from": "now-30m", "to": "now"}, "refresh": "10s", "timezone": "browser",
        "panels": panels,
    }
    out = pathlib.Path(__file__).parent / "dashboards" / filename
    out.write_text(json.dumps(dash, indent=2) + "\n")
    print(f"wrote {out.name}: {sum(1 for p in panels if p['type'] != 'row')} panels, "
          f"{sum(len(p.get('targets', [])) for p in panels)} queries")
    panels, y = [], 0


write("fincore-overview", "FinCore overview", "fincore-overview.json")

# --- SLO dashboard (ADR 0010) ------------------------------------------------
budget_steps = [{"color": "red", "value": None}, {"color": "orange", "value": 0.25}, {"color": "green", "value": 0.5}]
for i, (slo, title, target) in enumerate([("availability", "Availability", "99.9% of API requests not 5xx"),
                                          ("latency", "Latency", "99% of API requests within 100 ms")]):
    row(f"{title} SLO: {target}")
    stat(f"{title}: budget left (30 days)", f'slo:error_budget_remaining:ratio{{slo="{slo}"}}', 0, w=6, unit="percentunit",
         thresholds=budget_steps, desc="1 = untouched, 0 = spent, negative = SLO missed for the window.")
    stat(f"{title}: SLI (30 days)", f'1 - slo:sli_error:ratio_rate30d{{slo="{slo}"}}', 6, w=6, unit="percentunit",
         desc="Share of good requests over the last 30 days (as much data as Prometheus holds).")
    stat(f"{title}: burn rate (1h)", f'slo:sli_error:ratio_rate1h{{slo="{slo}"}} / on(slo) (1 - slo:objective:ratio{{slo="{slo}"}})', 12, w=6,
         thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}, {"color": "red", "value": 6}],
         desc="1 = spending the budget exactly over 30 days. Pages at 14.4 (1h) or 6 (6h).")
    stat(f"{title}: objective", f'slo:objective:ratio{{slo="{slo}"}}', 18, w=6, unit="percentunit")
    y += 4
    ts(f"{title}: burn rate by window",
       [(f'slo:sli_error:ratio_rate{w}{{slo="{slo}"}} / on(slo) (1 - slo:objective:ratio{{slo="{slo}"}})', w) for w in ("5m", "1h", "6h", "1d")],
       w=12, desc="Burn rate = error ratio / error budget. Fast burn pages at 14.4 (1h & 5m) or 6 (6h & 30m).")
    ts(f"{title}: error ratio", [(f'slo:sli_error:ratio_rate5m{{slo="{slo}"}}', "5m"), (f'slo:sli_error:ratio_rate1h{{slo="{slo}"}}', "1h"),
                                 (f'1 - slo:objective:ratio{{slo="{slo}"}}', "budget")], "percentunit", w=12, x=12)
    y += 8

write("fincore-slo", "FinCore SLOs", "fincore-slo.json")
