#!/usr/bin/env python3
"""Generates fincore_test.yml (promtool rule unit tests).

Static annotation text is read from the rules file, so a test can never
drift from the rule it checks. Templated text ($value) is written out here:
those strings are exactly what the on-call engineer will read.

Run after changing rules:  python3 devops/monitoring/prometheus/tests/generate.py
CI then runs:              promtool test rules fincore_test.yml
"""
import pathlib
import yaml

HERE = pathlib.Path(__file__).parent
RULE_FILES = ["fincore.yml", "slo.yml"]
ALERTS = {r["alert"]: r
          for f in RULE_FILES
          for g in yaml.safe_load((HERE.parent / "rules" / f).read_text())["groups"]
          for r in g["rules"] if "alert" in r}

API = 'job="fincore-api",instance="api:9090"'
WORKER = 'job="fincore-worker",instance="worker:9091"'


def ann(alert, **rendered):
    """The alert's annotations, with templated fields replaced by their
    expected rendering."""
    a = dict(ALERTS[alert]["annotations"])
    a.update(rendered)
    return a


def fires(t, alert, labels, **rendered):
    return {"eval_time": t, "alertname": alert,
            "exp_alerts": [{"exp_labels": {**ALERTS[alert]["labels"], **labels},
                            "exp_annotations": ann(alert, **rendered)}]}


def quiet(t, alert):
    return {"eval_time": t, "alertname": alert, "exp_alerts": []}


tests = [
    # --- money -------------------------------------------------------------
    {"name": "books unbalanced fires immediately; balanced books stay quiet",
     "interval": "1m",
     "input_series": [{"series": f"fincore_reconcile_ok{{{WORKER}}}", "values": "1 1 0 0"}],
     "alert_rule_test": [quiet("1m", "FinCoreBooksUnbalanced"),
                         fires("2m", "FinCoreBooksUnbalanced", {"job": "fincore-worker", "instance": "worker:9091"})]},
    {"name": "reconciliation stale after 15 min, not while it keeps succeeding",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_reconcile_last_success_timestamp_seconds{{{WORKER},case="stale"}}', "values": "0x30"},
         {"series": f'fincore_reconcile_last_success_timestamp_seconds{{{WORKER},case="fresh"}}', "values": "0+60x30"}],
     "alert_rule_test": [quiet("19m", "FinCoreReconcileStale"),
                         fires("25m", "FinCoreReconcileStale", {"job": "fincore-worker", "instance": "worker:9091", "case": "stale"},
                               summary="Reconciliation has not completed for 25m 0s")]},
    # --- availability ------------------------------------------------------
    {"name": "API down after 1 minute; a blip shorter than that does not page",
     "interval": "1m",
     "input_series": [{"series": f"up{{{API}}}", "values": "1 0 1 1 0 0 0"},
                      {"series": f"up{{{WORKER}}}", "values": "1x6"}],
     "alert_rule_test": [quiet("1m", "FinCoreAPIDown"),  # during the 1-minute blip
                         quiet("3m", "FinCoreAPIDown"),
                         fires("6m", "FinCoreAPIDown", {"job": "fincore-api", "instance": "api:9090"}),
                         quiet("6m", "FinCoreWorkerDown")]},
    {"name": "API never scraped at all (target missing) still pages",
     "interval": "1m",
     "input_series": [{"series": f"up{{{WORKER}}}", "values": "1x5"}],
     "alert_rule_test": [fires("3m", "FinCoreAPIDown", {"job": "fincore-api"})]},
    {"name": "worker down",
     "interval": "1m",
     "input_series": [{"series": f"up{{{WORKER}}}", "values": "1 0 0 0"},
                      {"series": f"up{{{API}}}", "values": "1x3"}],
     "alert_rule_test": [fires("3m", "FinCoreWorkerDown", {"job": "fincore-worker", "instance": "worker:9091"}),
                         quiet("3m", "FinCoreAPIDown")]},
    {"name": "database unavailable when /readyz keeps returning 503",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{API},method="GET",route="/readyz",status="200"}}', "values": "0+12x10"},
         {"series": f'fincore_http_requests_total{{{API},method="GET",route="/readyz",status="503"}}', "values": "0x4 0+12x5"}],
     "alert_rule_test": [quiet("4m", "FinCoreDatabaseUnavailable"),
                         fires("8m", "FinCoreDatabaseUnavailable", {})]},
    {"name": "5xx ratio over 1% with real traffic pages",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{API},method="POST",route="/api/v1/payments",status="201"}}', "values": "0+600x20"},
         {"series": f'fincore_http_requests_total{{{API},method="POST",route="/api/v1/payments",status="503"}}', "values": "0+12x20"}],
     "alert_rule_test": [fires("15m", "FinCoreHigh5xxRate", {"job": "fincore-api"}, summary="1.961% of API requests fail with 5xx")]},
    {"name": "5xx below 1% stays quiet",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{API},method="POST",route="/api/v1/payments",status="201"}}', "values": "0+600x20"},
         {"series": f'fincore_http_requests_total{{{API},method="POST",route="/api/v1/payments",status="500"}}', "values": "0+3x20"}],
     "alert_rule_test": [quiet("15m", "FinCoreHigh5xxRate")]},
    {"name": "too little traffic to judge: 1 request a minute, all failing, does not page",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{API},method="GET",route="/api/v1/me",status="500"}}', "values": "0+1x20"}],
     "alert_rule_test": [quiet("15m", "FinCoreHigh5xxRate")]},
    {"name": "the 5xx ratio is 0 (not missing) when there are no 5xx at all",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{API},method="GET",route="/api/v1/me",status="200"}}', "values": "0+60x10"}],
     "promql_expr_test": [{"expr": 'job:fincore_http_5xx:ratio_rate5m', "eval_time": "8m",
                           "exp_samples": [{"labels": 'job:fincore_http_5xx:ratio_rate5m{job="fincore-api"}', "value": 0}]}]},
    {"name": "p99 latency over 250 ms for 10 minutes",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_request_duration_seconds_bucket{{{API},method="GET",route="/api/v1/me",le="0.1"}}', "values": "0x30"},
         {"series": f'fincore_http_request_duration_seconds_bucket{{{API},method="GET",route="/api/v1/me",le="0.5"}}', "values": "0+60x30"},
         {"series": f'fincore_http_request_duration_seconds_bucket{{{API},method="GET",route="/api/v1/me",le="+Inf"}}', "values": "0+60x30"},
         {"series": f'fincore_http_requests_total{{{API},method="GET",route="/api/v1/me",status="200"}}', "values": "0+60x30"}],
     "alert_rule_test": [quiet("10m", "FinCoreHighLatency"),
                         fires("20m", "FinCoreHighLatency", {"job": "fincore-api"}, summary="API p99 latency is 496ms")]},
    {"name": "fast requests stay quiet",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_request_duration_seconds_bucket{{{API},method="GET",route="/api/v1/me",le="0.005"}}', "values": "0+60x30"},
         {"series": f'fincore_http_request_duration_seconds_bucket{{{API},method="GET",route="/api/v1/me",le="+Inf"}}', "values": "0+60x30"},
         {"series": f'fincore_http_requests_total{{{API},method="GET",route="/api/v1/me",status="200"}}', "values": "0+60x30"}],
     "alert_rule_test": [quiet("20m", "FinCoreHighLatency")]},
    {"name": "database pool saturated",
     "interval": "1m",
     "input_series": [{"series": f"fincore_db_pool_acquire_wait_seconds_total{{{API}}}", "values": "0+60x30"}],
     "alert_rule_test": [quiet("10m", "FinCoreDBPoolSaturated"),
                         fires("20m", "FinCoreDBPoolSaturated", {"job": "fincore-api", "instance": "api:9090"},
                               summary="Requests spend 1.00s per second waiting for a database connection")]},
    {"name": "AI service down for 5 minutes is a warning; a deployed, healthy one is quiet",
     "interval": "1m",
     "input_series": [{"series": 'up{job="fincore-ai",instance="172.18.0.9:9092"}', "values": "1 1 0 0 0 0 0 0 0"}],
     "alert_rule_test": [quiet("4m", "FinCoreAIServiceDown"),
                         fires("8m", "FinCoreAIServiceDown", {"job": "fincore-ai", "instance": "172.18.0.9:9092"})]},
    {"name": "AI service not deployed: no target, no alert",
     "interval": "1m",
     "input_series": [{"series": f"up{{{API}}}", "values": "1x10"}],
     "alert_rule_test": [quiet("10m", "FinCoreAIServiceDown")]},
    # --- outbox -------------------------------------------------------------
    {"name": "outbox lagging, then stuck",
     "interval": "1m",
     "input_series": [{"series": f"fincore_outbox_oldest_pending_age_seconds{{{WORKER}}}", "values": "0 0+60x20"}],
     "alert_rule_test": [quiet("2m", "FinCoreOutboxLagging"),
                         fires("8m", "FinCoreOutboxLagging", {"job": "fincore-worker", "instance": "worker:9091"},
                               summary="Notifications are 7m 0s behind"),
                         quiet("8m", "FinCoreOutboxStuck"),
                         fires("17m", "FinCoreOutboxStuck", {"job": "fincore-worker", "instance": "worker:9091"},
                               summary="Notifications are 16m 0s behind")]},
    {"name": "a lag that recovers inside 5 minutes does not page",
     "interval": "1m",
     "input_series": [{"series": f"fincore_outbox_oldest_pending_age_seconds{{{WORKER}}}", "values": "0 120 180 240 0 0 0 0 0"}],
     "alert_rule_test": [quiet("3m", "FinCoreOutboxLagging"),  # during the lag
                         quiet("8m", "FinCoreOutboxLagging")]},
    {"name": "failing events for 15 minutes",
     "interval": "1m",
     "input_series": [{"series": f"fincore_outbox_failing_events{{{WORKER}}}", "values": "2x20"}],
     "alert_rule_test": [quiet("10m", "FinCoreOutboxFailingEvents"),
                         fires("16m", "FinCoreOutboxFailingEvents", {"job": "fincore-worker", "instance": "worker:9091"},
                               summary="2 outbox events keep failing")]},
    {"name": "backlog cannot be measured",
     "interval": "1m",
     "input_series": [{"series": f"fincore_outbox_backlog_scrape_error{{{WORKER}}}", "values": "0 1x10"}],
     "alert_rule_test": [fires("7m", "FinCoreOutboxBacklogUnknown", {"job": "fincore-worker", "instance": "worker:9091"})]},
    # --- webhooks (ADR 0016) ---------------------------------------------------
    {"name": "webhook deliveries due and not sent for 10 minutes",
     "interval": "1m",
     "input_series": [{"series": f"fincore_webhook_overdue_deliveries{{{WORKER}}}", "values": "0 3x20"}],
     "alert_rule_test": [quiet("6m", "FinCoreWebhooksStuck"),
                         fires("12m", "FinCoreWebhooksStuck", {"job": "fincore-worker", "instance": "worker:9091"},
                               summary="3 webhook deliveries are due and not being sent")]},
    {"name": "a brief webhook backlog does not page",
     "interval": "1m",
     "input_series": [{"series": f"fincore_webhook_overdue_deliveries{{{WORKER}}}", "values": "0 5 5 5 0 0 0 0 0 0 0 0 0 0"}],
     "alert_rule_test": [quiet("3m", "FinCoreWebhooksStuck"), quiet("13m", "FinCoreWebhooksStuck")]},
    {"name": "most webhook attempts failing for 30 minutes",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_webhook_deliveries_total{{{WORKER},result="delivered"}}', "values": "0+1x60"},
         {"series": f'fincore_webhook_deliveries_total{{{WORKER},result="retry"}}', "values": "0+3x60"},
         {"series": f'fincore_webhook_deliveries_total{{{WORKER},result="failed"}}', "values": "0x60"}],
     "alert_rule_test": [quiet("30m", "FinCoreWebhookErrorsHigh"),
                         fires("50m", "FinCoreWebhookErrorsHigh", {},
                               summary="75% of webhook attempts are failing")]},
    {"name": "a trickle of webhook failures is not an outage",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_webhook_deliveries_total{{{WORKER},result="delivered"}}', "values": "0x60"},
         {"series": f'fincore_webhook_deliveries_total{{{WORKER},result="retry"}}', "values": "0+0.5x60"}],
     "alert_rule_test": [quiet("55m", "FinCoreWebhookErrorsHigh")]},
    {"name": "webhook failures are fine when most attempts succeed",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_webhook_deliveries_total{{{WORKER},result="delivered"}}', "values": "0+10x60"},
         {"series": f'fincore_webhook_deliveries_total{{{WORKER},result="retry"}}', "values": "0+4x60"}],
     "alert_rule_test": [quiet("55m", "FinCoreWebhookErrorsHigh")]},
    {"name": "emails due for 10 minutes and not sent",
     "interval": "1m",
     "input_series": [{"series": f"fincore_email_overdue_messages{{{WORKER}}}", "values": "0 2x20"}],
     "alert_rule_test": [quiet("6m", "FinCoreEmailsStuck"),
                         fires("12m", "FinCoreEmailsStuck", {"job": "fincore-worker", "instance": "worker:9091"},
                               summary="2 emails are due and not being sent")]},
    {"name": "a brief email backlog does not alert",
     "interval": "1m",
     "input_series": [{"series": f"fincore_email_overdue_messages{{{WORKER}}}", "values": "0 4 4 4 0 0 0 0 0 0 0 0 0 0"}],
     "alert_rule_test": [quiet("3m", "FinCoreEmailsStuck"), quiet("13m", "FinCoreEmailsStuck")]},
    {"name": "most email attempts failing for 30 minutes",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_email_messages_total{{{WORKER},result="sent"}}', "values": "0+0.2x60"},
         {"series": f'fincore_email_messages_total{{{WORKER},result="retry"}}', "values": "0+0.6x60"},
         {"series": f'fincore_email_messages_total{{{WORKER},result="failed"}}', "values": "0+0.2x60"}],
     "alert_rule_test": [quiet("30m", "FinCoreEmailErrorsHigh"),
                         fires("50m", "FinCoreEmailErrorsHigh", {},
                               summary="80% of email attempts are failing")]},
    {"name": "one refused address is not an outage",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_email_messages_total{{{WORKER},result="sent"}}', "values": "0x60"},
         {"series": f'fincore_email_messages_total{{{WORKER},result="failed"}}', "values": "0+0.1x60"}],
     "alert_rule_test": [quiet("55m", "FinCoreEmailErrorsHigh")]},
    {"name": "email failures are fine when most attempts succeed",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_email_messages_total{{{WORKER},result="sent"}}', "values": "0+3x60"},
         {"series": f'fincore_email_messages_total{{{WORKER},result="retry"}}', "values": "0+1x60"}],
     "alert_rule_test": [quiet("55m", "FinCoreEmailErrorsHigh")]},
    {"name": "payment events not reaching NATS for 5 minutes",
     "interval": "1m",
     "input_series": [{"series": f"fincore_stream_oldest_pending_seconds{{{WORKER}}}", "values": "0 60+60x15"}],
     "alert_rule_test": [quiet("10m", "FinCoreStreamLagging"),
                         fires("12m", "FinCoreStreamLagging", {"job": "fincore-worker", "instance": "worker:9091"},
                               summary="A payment event has waited 12m 0s to reach NATS")]},
    {"name": "a short NATS restart does not alert",
     "interval": "1m",
     "input_series": [{"series": f"fincore_stream_oldest_pending_seconds{{{WORKER}}}", "values": "0 60 120 180 240 0 0 0 0 0 0 0 0 0 0"}],
     "alert_rule_test": [quiet("4m", "FinCoreStreamLagging"), quiet("14m", "FinCoreStreamLagging")]},
    {"name": "live scoring disconnected for 10 minutes",
     "interval": "1m",
     "input_series": [{"series": 'fincore_ai_live_connected{job="fincore-ai",instance="172.18.0.9:9092"}', "values": "1 1 0x20"}],
     "alert_rule_test": [quiet("11m", "FinCoreLiveScoringDown"),
                         fires("14m", "FinCoreLiveScoringDown", {"job": "fincore-ai", "instance": "172.18.0.9:9092"})]},
    {"name": "live scoring reconnecting within minutes does not alert",
     "interval": "1m",
     "input_series": [{"series": 'fincore_ai_live_connected{job="fincore-ai",instance="172.18.0.9:9092"}', "values": "1 0 0 0 1 1 1 0 0 0 1x10"}],
     "alert_rule_test": [quiet("5m", "FinCoreLiveScoringDown"), quiet("15m", "FinCoreLiveScoringDown")]},
    {"name": "payments waiting to be scored for 15 minutes",
     "interval": "1m",
     "input_series": [{"series": 'fincore_ai_live_pending_events{job="fincore-ai",instance="172.18.0.9:9092"}', "values": "0 800x30"}],
     "alert_rule_test": [quiet("15m", "FinCoreLiveScoringBehind"),
                         fires("20m", "FinCoreLiveScoringBehind", {"job": "fincore-ai", "instance": "172.18.0.9:9092"},
                               summary="800 payments are waiting to be scored")]},
    {"name": "a burst of payments to score does not alert",
     "interval": "1m",
     "input_series": [{"series": 'fincore_ai_live_pending_events{job="fincore-ai",instance="172.18.0.9:9092"}', "values": "0 2000 1500 900 400 0x20"}],
     "alert_rule_test": [quiet("20m", "FinCoreLiveScoringBehind")]},
    # --- security -------------------------------------------------------------
    {"name": "sustained credential guessing, not a single burst",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_rate_limited_total{{{API},limit="login_account"}}', "values": "0+30x30"},
         {"series": f'fincore_rate_limited_total{{{API},limit="user"}}', "values": "0+600x30"}],
     "alert_rule_test": [fires("20m", "FinCoreCredentialAttack", {},
                               summary="Sustained credential guessing: 0.50 refused attempts per second")]},
    {"name": "password attempts refused per IP (before hashing) count as guessing too",
     "interval": "1m",
     "input_series": [{"series": f'fincore_rate_limited_total{{{API},limit="login_ip"}}', "values": "0+30x30"}],
     "alert_rule_test": [fires("20m", "FinCoreCredentialAttack", {},
                               summary="Sustained credential guessing: 0.50 refused attempts per second")]},
    {"name": "per-user throttling of a busy client is not an attack",
     "interval": "1m",
     "input_series": [{"series": f'fincore_rate_limited_total{{{API},limit="user"}}', "values": "0+600x30"}],
     "alert_rule_test": [quiet("20m", "FinCoreCredentialAttack")]},
]

# --- SLOs (ADR 0010): availability 99.9%, latency 99% < 100 ms ---------------
PAY = f'{API},method="POST",route="/api/v1/payments"'
tests += [
    {"name": "availability: 2% errors burn the budget fast (page) and slow (ticket)",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{PAY},status="201"}}', "values": "0+600x120"},
         {"series": f'fincore_http_requests_total{{{PAY},status="503"}}', "values": "0+12x120"}],
     "alert_rule_test": [
         fires("90m", "FinCoreAvailabilityBudgetBurnFast", {},
               description="1.961% of requests are failing with 5xx (SLO: 99.9% of API requests that do not fail with 5xx). At this rate the 30-day error budget lasts hours to days, not a month."),
         fires("90m", "FinCoreAvailabilityBudgetBurnSlow", {},
               description="1.961% of requests are failing with 5xx (SLO: 99.9% of API requests that do not fail with 5xx). Not urgent, but the 30-day error budget will run out before the month does.")]},
    {"name": "availability: a steady 0.4% leak raises the ticket, never the page",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{PAY},status="201"}}', "values": "0+996x1600"},
         {"series": f'fincore_http_requests_total{{{PAY},status="500"}}', "values": "0+4x1600"}],
     "alert_rule_test": [
         quiet("1560m", "FinCoreAvailabilityBudgetBurnFast"),
         fires("1560m", "FinCoreAvailabilityBudgetBurnSlow", {},
               description="0.4% of requests are failing with 5xx (SLO: 99.9% of API requests that do not fail with 5xx). Not urgent, but the 30-day error budget will run out before the month does.")]},
    {"name": "availability: errors well inside the budget stay quiet; budget left is exact",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{PAY},status="201"}}', "values": "0+1999x300"},
         {"series": f'fincore_http_requests_total{{{PAY},status="500"}}', "values": "0+1x300"}],
     "alert_rule_test": [quiet("240m", "FinCoreAvailabilityBudgetBurnFast"), quiet("240m", "FinCoreAvailabilityBudgetBurnSlow")],
     "promql_expr_test": [
         {"expr": 'slo:sli_error:ratio_rate1h{slo="availability"}', "eval_time": "240m",
          "exp_samples": [{"labels": 'slo:sli_error:ratio_rate1h{slo="availability"}', "value": 0.0005}]},
         {"expr": 'slo:error_budget_remaining:ratio{slo="availability"}', "eval_time": "240m",
          "exp_samples": [{"labels": 'slo:error_budget_remaining:ratio{slo="availability"}', "value": 0.5}]}]},
    {"name": "availability: no errors at all is a 0 error ratio and a full budget, not missing",
     "interval": "1m",
     "input_series": [{"series": f'fincore_http_requests_total{{{PAY},status="201"}}', "values": "0+600x90"}],
     "promql_expr_test": [
         {"expr": 'slo:error_budget_remaining:ratio{slo="availability"}', "eval_time": "80m",
          "exp_samples": [{"labels": 'slo:error_budget_remaining:ratio{slo="availability"}', "value": 1}]}]},
    # Each burn-rate pair, isolated: the scenario fires that pair and not the other.
    {"name": "fast pair 14.4x (1h/5m) alone: a sudden 10% burst after 6 healthy hours",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{PAY},status="201"}}', "values": "0+600x420"},
         {"series": f'fincore_http_requests_total{{{PAY},status="503"}}', "values": "0x360 0+66x60"}],
     "alert_rule_test": [fires("375m", "FinCoreAvailabilityBudgetBurnFast", {}, description='2.502% of requests are failing with 5xx (SLO: 99.9% of API requests that do not fail with 5xx). At this rate the 30-day error budget lasts hours to days, not a month.')]},
    {"name": "fast pair 6x (6h/30m) alone: a steady 1% for 6 hours",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{PAY},status="201"}}', "values": "0+600x400"},
         {"series": f'fincore_http_requests_total{{{PAY},status="503"}}', "values": "0+6x400"}],
     "alert_rule_test": [fires("380m", "FinCoreAvailabilityBudgetBurnFast", {}, description='0.9901% of requests are failing with 5xx (SLO: 99.9% of API requests that do not fail with 5xx). At this rate the 30-day error budget lasts hours to days, not a month.')]},
    {"name": "slow pair 1x (3d/6h) alone: a steady 0.2% for a day",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{PAY},status="201"}}', "values": "0+998x1600"},
         {"series": f'fincore_http_requests_total{{{PAY},status="500"}}', "values": "0+2x1600"}],
     "alert_rule_test": [quiet("1560m", "FinCoreAvailabilityBudgetBurnFast"),
                         fires("1560m", "FinCoreAvailabilityBudgetBurnSlow", {}, description='0.2% of requests are failing with 5xx (SLO: 99.9% of API requests that do not fail with 5xx). Not urgent, but the 30-day error budget will run out before the month does.')]},
    {"name": "slow pair 3x (1d/2h) alone: 0.4% for a day after two days of 20x busier clean traffic",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{PAY},status="201"}}', "values": "0+20000x2880 57600000+996x1600"},
         {"series": f'fincore_http_requests_total{{{PAY},status="500"}}', "values": "0x2880 0+4x1600"}],
     "alert_rule_test": [fires("4470m", "FinCoreAvailabilityBudgetBurnSlow", {}, description='0.4% of requests are failing with 5xx (SLO: 99.9% of API requests that do not fail with 5xx). Not urgent, but the 30-day error budget will run out before the month does.')],
     "promql_expr_test": [
         # proves the isolation: the 3-day ratio is below the 1x threshold,
         # so only the 3x (1d/2h) pair can be the one firing
         {"expr": 'slo:sli_error:ratio_rate3d{slo="availability"} < bool 0.001', "eval_time": "4300m",
          "exp_samples": [{"labels": '{slo="availability"}', "value": 1}]}]},
    {"name": "availability: the page stops within 30 min of the errors stopping (short windows)",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{PAY},status="201"}}', "values": "0+600x150"},
         {"series": f'fincore_http_requests_total{{{PAY},status="503"}}', "values": "0+18x60 1080+0x90"}],
     "alert_rule_test": [
         fires("50m", "FinCoreAvailabilityBudgetBurnFast", {},
               description="2.913% of requests are failing with 5xx (SLO: 99.9% of API requests that do not fail with 5xx). At this rate the 30-day error budget lasts hours to days, not a month."),
         quiet("100m", "FinCoreAvailabilityBudgetBurnFast")]},
    {"name": "availability: one failing request a minute is not enough traffic to page",
     "interval": "1m",
     "input_series": [{"series": f'fincore_http_requests_total{{{PAY},status="500"}}', "values": "0+1x120"}],
     "alert_rule_test": [quiet("90m", "FinCoreAvailabilityBudgetBurnFast")]},
    {"name": "health checks do not count: /readyz 503s are not API errors",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_requests_total{{{PAY},status="201"}}', "values": "0+600x120"},
         {"series": f'fincore_http_requests_total{{{API},method="GET",route="/readyz",status="503"}}', "values": "0+600x120"}],
     "alert_rule_test": [quiet("90m", "FinCoreAvailabilityBudgetBurnFast")]},
    {"name": "latency: 20% of requests over 100 ms burn the budget fast",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_request_duration_seconds_bucket{{{PAY},le="0.1"}}', "values": "0+480x120"},
         {"series": f'fincore_http_request_duration_seconds_count{{{PAY}}}', "values": "0+600x120"},
         {"series": f'fincore_http_requests_total{{{PAY},status="201"}}', "values": "0+600x120"}],
     "alert_rule_test": [
         fires("90m", "FinCoreLatencyBudgetBurnFast", {},
               description="20% of requests are slower than 100 ms (SLO: 99% of API requests answered within 100 ms). At this rate the 30-day error budget lasts hours to days, not a month."),
         fires("90m", "FinCoreLatencyBudgetBurnSlow", {},
               description="20% of requests are slower than 100 ms (SLO: 99% of API requests answered within 100 ms). Not urgent, but the 30-day error budget will run out before the month does.")]},
    {"name": "latency: 0.5% slow requests are inside the budget",
     "interval": "1m",
     "input_series": [
         {"series": f'fincore_http_request_duration_seconds_bucket{{{PAY},le="0.1"}}', "values": "0+597x300"},
         {"series": f'fincore_http_request_duration_seconds_count{{{PAY}}}', "values": "0+600x300"},
         {"series": f'fincore_http_requests_total{{{PAY},status="201"}}', "values": "0+600x300"}],
     "alert_rule_test": [quiet("240m", "FinCoreLatencyBudgetBurnFast"), quiet("240m", "FinCoreLatencyBudgetBurnSlow")]},
]

# Every alert must have a test in which it fires: a new alert without one
# fails here, and so in CI.
fired = {t["alertname"] for g in tests for t in g.get("alert_rule_test", []) if t["exp_alerts"]}
untested = sorted(set(ALERTS) - fired)
if untested:
    raise SystemExit(f"alerts without a firing test: {untested}")

# Every alert's runbook link must point at a heading in RUNBOOK.md
# (GitHub anchor rules), so a page never links to nothing.
import re
runbook = (HERE.parent.parent / "RUNBOOK.md").read_text()
anchors = {re.sub(r"[^a-z0-9 -]", "", h.lower()).replace(" ", "-") for h in re.findall(r"^## (.+)$", runbook, re.M)}
broken = sorted(a for a, r in ALERTS.items() if r["annotations"]["runbook_url"].split("#", 1)[1] not in anchors)
if broken:
    raise SystemExit(f"alerts whose runbook link has no heading in RUNBOOK.md: {broken}")

out = {"rule_files": [f"../rules/{f}" for f in RULE_FILES], "evaluation_interval": "1m", "tests": tests}
header = "# GENERATED by generate.py from rules/fincore.yml. Do not edit by hand.\n"
(HERE / "fincore_test.yml").write_text(header + yaml.safe_dump(out, sort_keys=False, width=200, allow_unicode=True))
print(f"wrote {len(tests)} test groups covering {len({t['alertname'] for g in tests for t in g.get('alert_rule_test', [])})} alerts")
