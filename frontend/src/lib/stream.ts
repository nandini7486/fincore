// Reads GET /api/v1/notifications/stream (Server-Sent Events, ADR 0014).
//
// EventSource cannot send an Authorization header, and tokens must not go in
// URLs (they end up in logs), so the stream is read with fetch.

import { ApiError, type Notification, type Session } from "./api";

export interface SseEvent {
  id?: string;
  event: string;
  data: string;
}

/**
 * Splits a byte stream into SSE events. Chunks may end anywhere: inside a
 * line, between "\r" and "\n", or inside a multi-byte character.
 */
export class SseParser {
  private buffer = "";
  private decoder = new TextDecoder();
  private event: { id?: string; event?: string; data: string[] } = { data: [] };

  push(chunk: Uint8Array): SseEvent[] {
    this.buffer += this.decoder.decode(chunk, { stream: true });
    const out: SseEvent[] = [];
    for (;;) {
      const m = /\r\n|\r|\n/.exec(this.buffer);
      // A lone "\r" at the very end may be the first half of "\r\n".
      if (!m || (m[0] === "\r" && m.index === this.buffer.length - 1)) break;
      const line = this.buffer.slice(0, m.index);
      this.buffer = this.buffer.slice(m.index + m[0].length);
      if (line === "") {
        if (this.event.data.length > 0 || this.event.event) {
          const ev: SseEvent = { event: this.event.event ?? "message", data: this.event.data.join("\n") };
          if (this.event.id !== undefined) ev.id = this.event.id;
          out.push(ev);
        }
        this.event = { data: [] };
        continue;
      }
      if (line.startsWith(":")) continue; // comment (keep-alive)
      const colon = line.indexOf(":");
      const field = colon < 0 ? line : line.slice(0, colon);
      let value = colon < 0 ? "" : line.slice(colon + 1);
      if (value.startsWith(" ")) value = value.slice(1);
      if (field === "data") this.event.data.push(value);
      else if (field === "event") this.event.event = value;
      else if (field === "id" && !value.includes("\0")) this.event.id = value;
    }
    return out;
  }
}

export type StreamState = "connecting" | "live" | "reconnecting" | "stopped";

export interface StreamHandlers {
  onNotification: (n: Notification) => void;
  onState: (s: StreamState) => void;
}

const sleep = (ms: number, signal: AbortSignal) =>
  new Promise<void>((resolve) => {
    const t = setTimeout(resolve, ms);
    signal.addEventListener("abort", () => { clearTimeout(t); resolve(); }, { once: true });
  });

/**
 * Keeps a notification stream open until signal aborts: reconnects with
 * backoff, resumes with Last-Event-ID, refreshes the token when the server
 * asks, and drops notifications already delivered (delivery is at least once).
 */
export async function followNotifications(
  session: Session,
  handlers: StreamHandlers,
  signal: AbortSignal,
): Promise<void> {
  const http = session.http;
  const seen = new Set<string>();
  let lastEventId: string | undefined;
  let backoff = 1000;
  while (!signal.aborted) {
    handlers.onState(lastEventId === undefined && backoff === 1000 ? "connecting" : "reconnecting");
    let reauthenticate = false;
    try {
      const headers: Record<string, string> = { Authorization: `Bearer ${await session.token()}` };
      if (lastEventId) headers["Last-Event-ID"] = lastEventId;
      const res = await http("/api/v1/notifications/stream", { headers, signal });
      if (res.status === 401) {
        reauthenticate = true;
      } else if (!res.ok || !res.body) {
        throw new ApiError(res.status, "STREAM_" + res.status, "stream refused");
      } else {
        handlers.onState("live");
        backoff = 1000;
        const parser = new SseParser();
        const reader = res.body.getReader();
        for (;;) {
          const { value, done } = await reader.read();
          if (done) break;
          for (const ev of parser.push(value)) {
            if (ev.id) lastEventId = ev.id;
            if (ev.event === "end") {
              reauthenticate = ev.data.includes("reauthenticate");
            } else if (ev.event === "notification") {
              const n = JSON.parse(ev.data) as Notification;
              if (!seen.has(n.notification_id)) {
                seen.add(n.notification_id);
                handlers.onNotification(n);
              }
            }
          }
        }
      }
    } catch (e) {
      if (signal.aborted) break;
      if (e instanceof ApiError && e.code === "NOT_SIGNED_IN") break; // session over
    }
    if (signal.aborted) break;
    if (reauthenticate) {
      try {
        await session.refresh();
        continue; // reconnect at once with the new token
      } catch {
        break; // refresh refused: the session has ended
      }
    }
    handlers.onState("reconnecting");
    await sleep(backoff, signal);
    backoff = Math.min(backoff * 2, 30_000);
  }
  handlers.onState("stopped");
}
