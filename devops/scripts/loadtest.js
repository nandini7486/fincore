// k6 load test for FinCore (Blueprint NFR-04 and §10 "Performance tests").
// Run it through devops/scripts/loadtest.sh, which starts the Compose stack,
// creates users and passes their tokens in TOKENS_FILE.
//
// PROFILE selects the workload:
//   steady  fixed arrival rates (50, 100, 200, 400 req/s) of a realistic mix
//   ramp    arrival rate ramps up until latency or errors break: the knee
//   hot     every transfer touches one of 2 accounts, ramping 100 -> 1500/s:
//           worst-case lock contention and the per-account ceiling
//
// Mix (steady, ramp): 40% transfers between random users, 10% retries of a
// transfer with the same Idempotency-Key, 50% reads (account, history,
// notifications). Every response is checked; a wrong status is an error.
import http from 'k6/http';
import { check } from 'k6';
import { Counter, Trend } from 'k6/metrics';

const BASE = __ENV.BASE_URL || 'http://127.0.0.1:18380';
const PROFILE = __ENV.PROFILE || 'steady';
const tokens = JSON.parse(open(__ENV.TOKENS_FILE));

const unexpected = new Counter('fincore_unexpected_responses');
const insufficient = new Counter('fincore_insufficient_funds');
const transferLatency = new Trend('fincore_transfer_ms', true);
const readLatency = new Trend('fincore_read_ms', true);

function stage(rate, start) {
  return {
    executor: 'constant-arrival-rate', rate, timeUnit: '1s', duration: '60s',
    startTime: start, preAllocatedVUs: 50, maxVUs: 400, gracefulStop: '5s',
    tags: { rate: String(rate) },
  };
}

const profiles = {
  steady: {
    r050: stage(50, '0s'),
    r100: stage(100, '65s'),
    r200: stage(200, '130s'),
    r400: stage(400, '195s'),
  },
  ramp: {
    ramp: {
      executor: 'ramping-arrival-rate', startRate: 100, timeUnit: '1s',
      preAllocatedVUs: 100, maxVUs: 1000,
      stages: [{ target: 2000, duration: '180s' }],
      tags: { rate: 'ramp' },
    },
  },
  hot: {
    // Ramp until the two hot rows saturate: every transfer serialises on
    // one of two row locks, so this finds the per-account ceiling.
    hot: {
      executor: 'ramping-arrival-rate', startRate: 100, timeUnit: '1s',
      preAllocatedVUs: 100, maxVUs: 1000,
      stages: [{ target: 1500, duration: '120s' }],
      tags: { rate: 'hot-ramp' },
    },
  },
};

export const options = {
  scenarios: profiles[PROFILE],
  summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  // Correctness is not negotiable: any unexpected status fails the run.
  thresholds: {
    fincore_unexpected_responses: ['count==0'],
    checks: ['rate==1'],
  },
  discardResponseBodies: false,
  // Tag series per stage so the report can show each rate separately.
  systemTags: ['status', 'method', 'name', 'scenario', 'group', 'expected_response'],
};

// Empty thresholds make k6 report each scenario (rate) separately.
for (const s of Object.keys(options.scenarios)) {
  for (const m of ['http_req_duration', 'http_reqs', 'fincore_transfer_ms', 'fincore_read_ms', 'http_req_failed']) {
    options.thresholds[`${m}{scenario:${s}}`] = [];
  }
}
// Regression guard set from the 2026-11-29 baseline (docs/performance):
// measured p99 was 2.5-3.7 ms at every steady stage; 10 ms leaves room for
// laptop noise but catches a real regression. Ramps have no latency target:
// their job is to find the limit.
if (PROFILE === 'steady') {
  for (const s of Object.keys(options.scenarios)) {
    options.thresholds[`http_req_duration{scenario:${s}}`] = ['p(99)<10'];
  }
}

const json = { 'Content-Type': 'application/json' };
const auth = (t) => ({ Authorization: `Bearer ${t}` });

export function setup() {
  const accounts = [];
  for (const t of tokens.users) {
    const a = http.post(`${BASE}/api/v1/accounts`, null, { headers: auth(t) });
    if (a.status !== 201) throw new Error(`create account: ${a.status} ${a.body}`);
    const id = a.json('account_id');
    const top = http.post(`${BASE}/api/v1/accounts/${id}/topups`,
      JSON.stringify({ amount: '10000000.00', currency: 'INR' }),
      { headers: { ...json, ...auth(tokens.admin), 'Idempotency-Key': crypto.randomUUID() } });
    if (top.status !== 201) throw new Error(`top-up: ${top.status} ${top.body}`);
    accounts.push({ token: t, id });
  }
  return { accounts };
}

function pick(n, not) {
  let i;
  do { i = Math.floor(Math.random() * n); } while (i === not);
  return i;
}

function pay(from, to, key, name) {
  const amount = (1 + Math.floor(Math.random() * 5000) / 100).toFixed(2);
  return http.post(`${BASE}/api/v1/payments`,
    JSON.stringify({ sender_account_id: from.id, receiver_account_id: to.id, amount, currency: 'INR' }),
    { headers: { ...json, ...auth(from.token), 'Idempotency-Key': key }, tags: { name } });
}

function expectStatus(res, ok, what) {
  const good = ok.includes(res.status);
  check(res, { [what]: () => good });
  if (!good) {
    unexpected.add(1, { what, status: String(res.status) });
    if (__ENV.DEBUG) console.warn(`${what}: ${res.status} ${res.body}`);
  }
  if (res.status === 422) insufficient.add(1);
  return good;
}

export default function (data) {
  const acc = data.accounts;
  if (PROFILE === 'hot') {
    // Two accounts send to each other and receive from everyone: every
    // transfer waits on one of two row locks.
    const hot = Math.floor(Math.random() * 2);
    const res = Math.random() < 0.5
      ? pay(acc[hot], acc[pick(acc.length, hot)], crypto.randomUUID(), 'POST /payments')
      : pay(acc[pick(acc.length, hot)], acc[hot], crypto.randomUUID(), 'POST /payments');
    transferLatency.add(res.timings.duration);
    // 503 is the documented lock_timeout answer under contention.
    expectStatus(res, [201, 503], 'hot transfer 201 or 503');
    return;
  }

  const r = Math.random();
  const me = Math.floor(Math.random() * acc.length);
  if (r < 0.40) {
    const res = pay(acc[me], acc[pick(acc.length, me)], crypto.randomUUID(), 'POST /payments');
    transferLatency.add(res.timings.duration);
    expectStatus(res, [201], 'transfer 201');
  } else if (r < 0.50) {
    const key = crypto.randomUUID();
    const to = acc[pick(acc.length, me)];
    const first = pay(acc[me], to, key, 'POST /payments');
    expectStatus(first, [201], 'retry: first 201');
    const again = http.post(`${BASE}/api/v1/payments`, first.request.body,
      { headers: { ...json, ...auth(acc[me].token), 'Idempotency-Key': key }, tags: { name: 'POST /payments (replay)' } });
    expectStatus(again, [201], 'retry: replay 201');
    check(again, {
      'replay is marked': (x) => x.headers['Idempotent-Replayed'] === 'true',
      'replay returns the same payment': (x) => x.status !== 201 || first.status !== 201 ||
        x.json('payment_id') === first.json('payment_id'),
    });
  } else if (r < 0.70) {
    const res = http.get(`${BASE}/api/v1/accounts/${acc[me].id}`, { headers: auth(acc[me].token), tags: { name: 'GET /accounts/{id}' } });
    readLatency.add(res.timings.duration);
    expectStatus(res, [200], 'account 200');
  } else if (r < 0.90) {
    const res = http.get(`${BASE}/api/v1/accounts/${acc[me].id}/payments?limit=20`, { headers: auth(acc[me].token), tags: { name: 'GET /accounts/{id}/payments' } });
    readLatency.add(res.timings.duration);
    expectStatus(res, [200], 'history 200');
  } else {
    const res = http.get(`${BASE}/api/v1/notifications?limit=20`, { headers: auth(acc[me].token), tags: { name: 'GET /notifications' } });
    readLatency.add(res.timings.duration);
    expectStatus(res, [200], 'notifications 200');
  }
}

export function handleSummary(data) {
  return { [`/out/summary-${PROFILE}.json`]: JSON.stringify(data, null, 2) };
}
