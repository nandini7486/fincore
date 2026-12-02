# FinCore dashboard

React + TypeScript (Vite). Sign in, see balances, send money, read history and
see money arrive live. Design: [ADR 0015](../docs/decisions/0015-dashboard.md).

```sh
npm ci
npm run dev          # http://localhost:5173, proxies /api to the API on :8080
npm run lint && npm run typecheck && npm test && npm run build
```

In containers (nginx in front of the API):

```sh
docker compose -f devops/docker-compose.yml --profile web up -d --build --wait   # http://127.0.0.1:8081
```

End to end with two real browsers: `devops/scripts/web-check.sh`.

| Path | What it is |
|---|---|
| `src/lib/money.ts` | Amount rules (same as the API) and ₹ formatting; strings only, never floats |
| `src/lib/api.ts` | Session (tokens, single-flight refresh) and the endpoints |
| `src/lib/stream.ts` | The live notification stream: SSE parser, reconnect, `Last-Event-ID` |
| `src/components/` | The screens |
| `e2e/` | Playwright tests, run by `web-check.sh` against the real stack |
| `nginx.conf`, `Dockerfile` | Serving and proxying |
