// The API client. One Session per signed-in browser tab.
//
// - The access token (15 minutes) lives only in memory.
// - The refresh token is kept in sessionStorage so a reload of this tab stays
//   signed in. It is cleared on sign-out and never shared with other tabs.
// - Refresh tokens are single use, and presenting a spent one ends every
//   session of the user (the server treats it as theft). So refreshes are
//   single-flight, and a duplicated tab (which copies sessionStorage) gives
//   up the copied token instead of using it: see claim().
// - Every sign-in and sign-out starts a new generation. An answer to a
//   request from an older generation is dropped, so nothing that was in
//   flight at sign-out can sign the tab back in or act as the next user.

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
const HOLDER_KEY = "fincore.holder"; // which page holds the refresh token
const CLAIM_WAIT_MS = 150;

type Fetch = typeof fetch;

/** How tabs of this origin talk (a BroadcastChannel in the browser). */
export interface TabChannel {
  postMessage(message: unknown): void;
  addEventListener(type: "message", listener: (e: MessageEvent) => void): void;
  removeEventListener(type: "message", listener: (e: MessageEvent) => void): void;
}

const browserTabs = (): TabChannel | null =>
  typeof BroadcastChannel === "function" ? new BroadcastChannel("fincore.session") : null;

const notSignedIn = () => new ApiError(401, "NOT_SIGNED_IN", "Please sign in.");

function randomId(): string {
  // getRandomValues works on plain http too, unlike crypto.randomUUID.
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");
}

export class Session {
  private access: string | null = null;
  private refreshing: Promise<void> | null = null;
  private generation = 0;
  private readonly id = randomId(); // this page, as the holder of the refresh token
  private tabs: TabChannel | null | undefined;
  private endListeners = new Set<() => void>();

  constructor(
    /** The transport for every request of this session, the stream included. */
    readonly http: Fetch = (...a) => fetch(...a),
    private readonly store: Pick<Storage, "getItem" | "setItem" | "removeItem"> = sessionStorage,
    private readonly openTabs: () => TabChannel | null = browserTabs,
  ) {}

  /** Calls listener when the session ends (sign-out, or refresh refused). Returns an unsubscribe function. */
  onEnded(listener: () => void): () => void {
    this.endListeners.add(listener);
    return () => this.endListeners.delete(listener);
  }

  /** Whether a refresh token is held (the tab can try to resume). */
  get canResume(): boolean {
    return this.store.getItem(REFRESH_KEY) !== null;
  }

  /**
   * Makes this page the holder of the stored refresh token, unless another
   * open tab already holds it: then this tab is a duplicate (the browser
   * copied sessionStorage), and it drops the token rather than spend one
   * the original will also spend. Returns whether the tab can resume.
   */
  async claim(): Promise<boolean> {
    if (!this.canResume) return false;
    const holder = this.store.getItem(HOLDER_KEY);
    if (holder === this.id) return true;
    const tabs = this.channel();
    if (holder && tabs && (await this.isAlive(tabs, holder))) {
      this.store.removeItem(REFRESH_KEY);
      this.store.removeItem(HOLDER_KEY);
      return false;
    }
    this.store.setItem(HOLDER_KEY, this.id);
    return true;
  }

  async login(email: string, password: string): Promise<void> {
    const previous = this.store.getItem(REFRESH_KEY);
    const gen = ++this.generation;
    this.access = null;
    this.refreshing = null;
    const t = await this.call<Tokens>("POST", "/api/v1/auth/login", { email, password }, {});
    if (gen !== this.generation) {
      void this.revoke(t.refresh_token); // signed out meanwhile: end the session just made
      throw notSignedIn();
    }
    this.keep(t);
    if (previous) void this.revoke(previous); // a session this tab no longer uses
  }

  /** Gets a new access token with the stored refresh token. Concurrent calls share one request. */
  refresh(): Promise<void> {
    if (!this.refreshing) {
      const p = this.doRefresh().finally(() => {
        if (this.refreshing === p) this.refreshing = null;
      });
      this.refreshing = p;
    }
    return this.refreshing;
  }

  private async doRefresh(): Promise<void> {
    const gen = this.generation;
    const refreshToken = this.store.getItem(REFRESH_KEY);
    if (!refreshToken) throw notSignedIn();
    let t: Tokens;
    try {
      t = await this.call<Tokens>("POST", "/api/v1/auth/refresh", { refresh_token: refreshToken }, {});
    } catch (e) {
      if (gen === this.generation && e instanceof ApiError && e.status === 401) this.end();
      throw e;
    }
    // Signed out (or in again) while this was in flight: the answer belongs
    // to a session the user has left. The server ended it with the sign-out.
    if (gen !== this.generation) throw notSignedIn();
    this.keep(t);
  }

  /**
   * Signs out. One session: the tab is signed out at once, and the server
   * is asked to end the session (best effort: if it cannot be reached, the
   * token is forgotten anyway). Everywhere: the tab stays signed in until
   * the server confirms, and a failure is thrown so the user can retry.
   */
  async logout(everywhere = false): Promise<void> {
    if (everywhere) {
      await this.request("POST", "/api/v1/auth/logout-all");
      this.end();
      return;
    }
    const refreshToken = this.store.getItem(REFRESH_KEY);
    if (refreshToken === null && this.access === null) {
      this.generation++; // already signed out; still drop a sign-in in flight
      return;
    }
    this.end();
    if (refreshToken) await this.revoke(refreshToken);
  }

  /** The current access token, refreshing first if there is none. */
  async token(): Promise<string> {
    if (!this.access) await this.refresh();
    if (!this.access) throw notSignedIn();
    return this.access;
  }

  /**
   * An authenticated request. On 401 the access token is refreshed once and
   * the request repeated (safe for payments: they carry an Idempotency-Key),
   * unless the user signed out or in meanwhile: then it is not repeated.
   */
  async request<T>(method: string, path: string, body?: unknown, headers: Record<string, string> = {}): Promise<T> {
    const gen = this.generation;
    const send = (token: string) => {
      if (gen !== this.generation) throw notSignedIn();
      return this.call<T>(method, path, body, { ...headers, Authorization: `Bearer ${token}` });
    };
    // Getting a token may itself refresh; if that fails, the session is over
    // and its error (not a generic 401) is what the caller sees.
    const token = await this.token();
    try {
      return await send(token);
    } catch (e) {
      if (!(e instanceof ApiError) || e.status !== 401) throw e;
      if (this.access === token) this.access = null; // keep a newer one another request got
      return send(await this.token());
    }
  }

  private keep(t: Tokens) {
    this.access = t.access_token;
    this.store.setItem(REFRESH_KEY, t.refresh_token);
    this.store.setItem(HOLDER_KEY, this.id);
    this.channel(); // answer duplicates of this tab from now on
  }

  private end() {
    this.generation++;
    this.access = null;
    this.refreshing = null;
    this.store.removeItem(REFRESH_KEY);
    this.store.removeItem(HOLDER_KEY);
    for (const l of this.endListeners) l();
  }

  private async revoke(refreshToken: string): Promise<void> {
    try {
      await this.call("POST", "/api/v1/auth/logout", { refresh_token: refreshToken }, {});
    } catch {
      // Best effort: this tab has forgotten the token either way.
    }
  }

  private channel(): TabChannel | null {
    if (this.tabs === undefined) {
      this.tabs = this.openTabs();
      this.tabs?.addEventListener("message", (e: MessageEvent) => {
        const m = e.data as { type?: string; id?: string } | null;
        if (m?.type === "holder?" && m.id === this.id && this.store.getItem(HOLDER_KEY) === this.id) {
          this.tabs?.postMessage({ type: "holder!", id: this.id });
        }
      });
    }
    return this.tabs;
  }

  private isAlive(tabs: TabChannel, holder: string): Promise<boolean> {
    return new Promise((resolve) => {
      const done = (alive: boolean) => {
        clearTimeout(timer);
        tabs.removeEventListener("message", listener);
        resolve(alive);
      };
      const listener = (e: MessageEvent) => {
        const m = e.data as { type?: string; id?: string } | null;
        if (m?.type === "holder!" && m.id === holder) done(true);
      };
      const timer = setTimeout(() => done(false), CLAIM_WAIT_MS);
      tabs.addEventListener("message", listener);
      tabs.postMessage({ type: "holder?", id: holder });
    });
  }

  private async call<T>(method: string, path: string, body: unknown, headers: Record<string, string>): Promise<T> {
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

export interface Webhook {
  webhook_id: string;
  url: string;
  secret?: string; // only when just created or rotated
  created_at: string;
}

export interface WebhookDelivery {
  delivery_id: string;
  event_type: string;
  payment_id: string;
  direction: "debit" | "credit";
  status: "pending" | "delivered" | "failed";
  attempts: number;
  last_status_code: number | null;
  last_error: string | null;
  next_attempt_at: string | null;
  created_at: string;
  delivered_at: string | null;
}

/** ADR 0017: receipts can be turned off; security emails cannot. */
export interface Preferences {
  email_receipts: boolean;
}

const hookPath = (id: string) => `/api/v1/webhooks/${encodeURIComponent(id)}`;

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
  webhooks: (s: Session) => s.request<{ webhooks: Webhook[] }>("GET", "/api/v1/webhooks").then((r) => r.webhooks),
  addWebhook: (s: Session, url: string) => s.request<Webhook>("POST", "/api/v1/webhooks", { url }),
  removeWebhook: (s: Session, id: string) => s.request<undefined>("DELETE", hookPath(id)),
  rotateWebhookSecret: (s: Session, id: string) => s.request<Webhook>("POST", hookPath(id) + "/rotate-secret"),
  webhookDeliveries: (s: Session, id: string, cursor?: string) =>
    s.request<{ deliveries: WebhookDelivery[]; next_cursor: string | null }>(
      "GET", hookPath(id) + "/deliveries?limit=20" + (cursor ? `&cursor=${encodeURIComponent(cursor)}` : "")),
  resendDelivery: (s: Session, id: string, deliveryId: string) =>
    s.request<undefined>("POST", hookPath(id) + `/deliveries/${encodeURIComponent(deliveryId)}/retry`),
  preferences: (s: Session) => s.request<Preferences>("GET", "/api/v1/me/preferences"),
  setEmailReceipts: (s: Session, on: boolean) =>
    s.request<Preferences>("PUT", "/api/v1/me/preferences", { email_receipts: on }),
};
