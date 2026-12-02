// The API client. One Session per signed-in browser tab.
//
// - The access token (15 minutes) lives only in memory.
// - The refresh token is kept in sessionStorage so a reload of this tab stays
//   signed in. It is cleared on logout and never shared with other tabs.
// - Refresh tokens are single use, and presenting a used one ends every
//   session (the server treats it as theft). So refreshes are single-flight:
//   concurrent callers share one refresh request.

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    readonly requestId?: string,
    readonly paymentId?: string,
  ) {
    super(message);
  }
}

export interface Me {
  user_id: string;
  name: string;
  email: string;
  role: "USER" | "ADMIN";
}

export interface Account {
  account_id: string;
  currency: string;
  balance: string;
  status: string;
}

export interface Payment {
  payment_id: string;
  type: "TRANSFER" | "TOPUP";
  sender_account_id: string;
  receiver_account_id: string;
  amount: string;
  status: "SUCCESS" | "FAILED";
  failure_reason?: string;
  created_at: string;
}

export interface Notification {
  notification_id: string;
  message: string;
  payment_id: string;
  created_at: string;
}

interface Tokens {
  access_token: string;
  refresh_token: string;
}

const REFRESH_KEY = "fincore.refresh";

type Fetch = typeof fetch;

export class Session {
  private access: string | null = null;
  private refreshing: Promise<void> | null = null;
  private endListeners = new Set<() => void>();

  constructor(
    /** The transport for every request of this session, the stream included. */
    readonly http: Fetch = (...a) => fetch(...a),
    private readonly store: Pick<Storage, "getItem" | "setItem" | "removeItem"> = sessionStorage,
  ) {}

  /** Calls listener when the session ends (logout, or refresh refused). Returns an unsubscribe function. */
  onEnded(listener: () => void): () => void {
    this.endListeners.add(listener);
    return () => this.endListeners.delete(listener);
  }

  /** Whether a refresh token is held (the tab can try to resume). */
  get canResume(): boolean {
    return this.store.getItem(REFRESH_KEY) !== null;
  }

  async login(email: string, password: string): Promise<void> {
    const t = await this.call<Tokens>("POST", "/api/v1/auth/login", { email, password }, {}, false);
    this.keep(t);
  }

  /** Gets a new access token with the stored refresh token. Concurrent calls share one request. */
  refresh(): Promise<void> {
    this.refreshing ??= this.doRefresh().finally(() => {
      this.refreshing = null;
    });
    return this.refreshing;
  }

  private async doRefresh(): Promise<void> {
    const refreshToken = this.store.getItem(REFRESH_KEY);
    if (!refreshToken) throw new ApiError(401, "NOT_SIGNED_IN", "Please sign in.");
    try {
      this.keep(await this.call<Tokens>("POST", "/api/v1/auth/refresh", { refresh_token: refreshToken }, {}, false));
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) this.end();
      throw e;
    }
  }

  async logout(everywhere = false): Promise<void> {
    const refreshToken = this.store.getItem(REFRESH_KEY);
    try {
      if (everywhere) await this.request("POST", "/api/v1/auth/logout-all");
      else if (refreshToken) await this.call("POST", "/api/v1/auth/logout", { refresh_token: refreshToken }, {}, false);
    } finally {
      this.end();
    }
  }

  /** The current access token, refreshing first if there is none. */
  async token(): Promise<string> {
    if (!this.access) await this.refresh();
    if (!this.access) throw new ApiError(401, "NOT_SIGNED_IN", "Please sign in.");
    return this.access;
  }

  /**
   * An authenticated request. On 401 the access token is refreshed once and
   * the request repeated (safe for payments: they carry an Idempotency-Key).
   */
  async request<T>(method: string, path: string, body?: unknown, headers: Record<string, string> = {}): Promise<T> {
    const send = (token: string) =>
      this.call<T>(method, path, body, { ...headers, Authorization: `Bearer ${token}` }, true);
    // Getting a token may itself refresh; if that fails, the session is over
    // and its error (not a generic 401) is what the caller sees.
    const token = await this.token();
    try {
      return await send(token);
    } catch (e) {
      if (!(e instanceof ApiError) || e.status !== 401) throw e;
      this.access = null;
      return send(await this.token());
    }
  }

  private keep(t: Tokens) {
    this.access = t.access_token;
    this.store.setItem(REFRESH_KEY, t.refresh_token);
  }

  private end() {
    this.access = null;
    this.store.removeItem(REFRESH_KEY);
    for (const l of this.endListeners) l();
  }

  private async call<T>(
    method: string,
    path: string,
    body: unknown,
    headers: Record<string, string>,
    authed: boolean,
  ): Promise<T> {
    const init: RequestInit = { method, headers: { ...headers } };
    if (body !== undefined) {
      init.body = JSON.stringify(body);
      (init.headers as Record<string, string>)["Content-Type"] = "application/json";
    }
    const res = await this.http(path, init);
    if (res.status === 204) return undefined as T;
    const text = await res.text();
    let data: unknown = null;
    try {
      data = text ? JSON.parse(text) : null;
    } catch {
      // not JSON: a proxy error page
    }
    if (!res.ok) {
      const err = (data as { error?: { code?: string; message?: string; request_id?: string; payment_id?: string } } | null)?.error;
      if (res.status === 401 && !authed) this.access = null;
      throw new ApiError(
        res.status,
        err?.code ?? "HTTP_" + res.status,
        err?.message ?? `Request failed (${res.status}).`,
        err?.request_id,
        err?.payment_id,
      );
    }
    return data as T;
  }
}

/** A fresh Idempotency-Key for one logical payment. Reuse it on retries. */
export function newIdempotencyKey(): string {
  return crypto.randomUUID();
}

// The endpoints the dashboard uses.
export const api = {
  me: (s: Session) => s.request<Me>("GET", "/api/v1/me"),
  accounts: (s: Session) => s.request<{ accounts: Account[] }>("GET", "/api/v1/accounts").then((r) => r.accounts),
  openAccount: (s: Session) => s.request<Account>("POST", "/api/v1/accounts"),
  history: (s: Session, accountId: string, cursor?: string) =>
    s.request<{ payments: Payment[]; next_cursor: string | null }>(
      "GET",
      `/api/v1/accounts/${encodeURIComponent(accountId)}/payments?limit=20` + (cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""),
    ),
  notifications: (s: Session) =>
    s.request<{ notifications: Notification[] }>("GET", "/api/v1/notifications?limit=20").then((r) => r.notifications),
  pay: (s: Session, key: string, from: string, to: string, amount: string) =>
    s.request<Payment>("POST", "/api/v1/payments",
      { sender_account_id: from, receiver_account_id: to, amount, currency: "INR" }, { "Idempotency-Key": key }),
  topUp: (s: Session, key: string, accountId: string, amount: string) =>
    s.request<Payment>("POST", `/api/v1/accounts/${encodeURIComponent(accountId)}/topups`,
      { amount, currency: "INR" }, { "Idempotency-Key": key }),
};
