import type { Browser, BrowserContext, BrowserType as PwBrowserType } from "playwright-core";
import type { SessionConfig, SessionResult, DownloadFileInfo, GridConnection } from "./types";
import { BrowserGridError, WaitTimeoutError } from "./errors";

const CLIENT_ONLY_KEYS = new Set(["wait", "waitTimeout"]);

export class BrowserGrid {
  private readonly gridUrl: string;
  private readonly headers: Record<string, string>;
  private config: Record<string, unknown> = {};
  private sessionId: string | null = null;
  private wait = true;
  private waitTimeout = 300;
  private contextKey: string | null = null;

  private browser: Browser | null = null;
  private context: BrowserContext | null = null;

  constructor(gridUrl = "http://localhost:9090", apiKey?: string) {
    this.gridUrl = gridUrl.replace(/\/+$/, "");
    this.headers = apiKey ? { Authorization: `Bearer ${apiKey}` } : {};
  }

  configure(config: SessionConfig): this {
    const raw: Record<string, unknown> = {};
    for (const [key, value] of Object.entries(config)) {
      if (value !== undefined) {
        raw[key] = value;
      }
    }

    if ("wait" in raw) {
      this.wait = raw.wait as boolean;
      delete raw.wait;
    }
    if ("waitTimeout" in raw) {
      this.waitTimeout = raw.waitTimeout as number;
      delete raw.waitTimeout;
    }

    this.contextKey = (raw.contextKey as string) ?? null;
    this.config = raw;
    return this;
  }

  private async createSession(): Promise<Record<string, unknown>> {
    const serverConfig: Record<string, unknown> = {};
    for (const [key, value] of Object.entries(this.config)) {
      if (!CLIENT_ONLY_KEYS.has(key)) {
        serverConfig[toSnakeCase(key)] = value;
      }
    }

    const deadline = Date.now() + this.waitTimeout * 1000;
    let delay = 1000;

    for (;;) {
      const response = await fetch(`${this.gridUrl}/api/sessions`, {
        method: "POST",
        headers: { ...this.headers, "Content-Type": "application/json" },
        body: JSON.stringify(serverConfig),
        signal: AbortSignal.timeout(60_000),
      });

      if (response.status === 503 && this.wait) {
        if (Date.now() + delay > deadline) {
          throw new WaitTimeoutError(this.waitTimeout);
        }
        await sleep(delay);
        delay = Math.min(delay * 2, 5000);
        continue;
      }

      if (!response.ok) {
        const body = await response.json().catch(() => ({}));
        throw new BrowserGridError(
          (body as Record<string, string>).error || `HTTP ${response.status}`,
          response.status,
          body,
        );
      }

      return (await response.json()) as Record<string, unknown>;
    }
  }

  async connect(): Promise<GridConnection> {
    const data = await this.createSession();
    this.sessionId = data.id as string;

    const browserType = (data.browser_type as string) || "camoufox";
    const useCDP = data.cdp === true;
    const contextOptions = (data.context_options as Record<string, unknown>) || {};
    const initScripts = (data.init_scripts as string[]) || [];

    const { chromium, firefox } = await import("playwright-core");

    if (useCDP) {
      // CDP-native browsers (e.g. Lightpanda): connect via Chrome DevTools Protocol.
      this.browser = await chromium.connectOverCDP(data.ws_endpoint as string);
      const contexts = this.browser.contexts();
      this.context = contexts.length > 0 ? contexts[0] : await this.browser.newContext();
    } else {
      // Playwright-launched browsers: connect via Playwright WebSocket protocol.
      const storageState = contextOptions.storage_state;
      delete contextOptions.storage_state;

      const pwBrowserType: PwBrowserType = browserType === "chromium" ? chromium : firefox;
      this.browser = await pwBrowserType.connect(data.ws_endpoint as string);

      if (storageState) {
        contextOptions.storage_state = storageState;
      }
      // Playwright JS API accepts snake_case context option keys
      this.context = await this.browser.newContext(contextOptions as Record<string, never>);

      for (const script of initScripts) {
        await this.context.addInitScript(script);
      }
    }

    let closed = false;
    const closeFn = async () => {
      if (closed) return;
      closed = true;
      await this.close();
    };

    return {
      context: this.context,
      close: closeFn,
      [Symbol.asyncDispose]: closeFn,
    };
  }

  async close(): Promise<void> {
    try {
      await this.saveState();
    } catch { /* continue cleanup */ }

    if (this.context) {
      try { await this.context.close(); } catch { /* continue */ }
      this.context = null;
    }

    if (this.browser) {
      try { await this.browser.close(); } catch { /* continue */ }
      this.browser = null;
    }

    try { await this.kill(); } catch { /* continue */ }
  }

  private async saveState(): Promise<void> {
    if (!this.contextKey || !this.context) return;
    const state = await this.context.storageState();
    await fetch(`${this.gridUrl}/api/contexts/${this.contextKey}/state`, {
      method: "PUT",
      headers: { ...this.headers, "Content-Type": "application/json" },
      body: JSON.stringify({ storage_state: state }),
      signal: AbortSignal.timeout(30_000),
    });
  }

  async getSession(): Promise<SessionResult> {
    const data = await this.createSession();
    this.sessionId = data.id as string;
    return {
      id: data.id as string,
      wsEndpoint: data.ws_endpoint as string,
      browserType: (data.browser_type as string) || "camoufox",
      contextOptions: (data.context_options as Record<string, unknown>) || {},
      initScripts: (data.init_scripts as string[]) || [],
      cdp: data.cdp === true ? true : undefined,
    };
  }

  async getWs(): Promise<string> {
    const data = await this.createSession();
    this.sessionId = data.id as string;
    return data.ws_endpoint as string;
  }

  async listDownloads(sessionId?: string): Promise<DownloadFileInfo[]> {
    const sid = sessionId || this.sessionId;
    if (!sid) throw new Error("No sessionId provided and no active session");

    const response = await fetch(`${this.gridUrl}/api/sessions/${sid}/downloads`, {
      headers: this.headers,
      signal: AbortSignal.timeout(30_000),
    });
    if (!response.ok) {
      throw new BrowserGridError(`HTTP ${response.status}`, response.status);
    }
    const data = (await response.json()) as { files?: DownloadFileInfo[] };
    return data.files || [];
  }

  async getDownload(filename: string, sessionId?: string): Promise<ArrayBuffer> {
    const sid = sessionId || this.sessionId;
    if (!sid) throw new Error("No sessionId provided and no active session");

    const response = await fetch(
      `${this.gridUrl}/api/sessions/${sid}/downloads/${filename}`,
      { headers: this.headers, signal: AbortSignal.timeout(60_000) },
    );
    if (!response.ok) {
      throw new BrowserGridError(`HTTP ${response.status}`, response.status);
    }
    return response.arrayBuffer();
  }

  async saveDownload(filename: string, dest: string, sessionId?: string): Promise<string> {
    const data = await this.getDownload(filename, sessionId);
    const fs = await import("node:fs/promises");
    const path = await import("node:path");

    let finalPath = dest;
    try {
      const stat = await fs.stat(dest);
      if (stat.isDirectory()) {
        finalPath = path.join(dest, filename);
      }
    } catch {
      // dest doesn't exist yet, use as-is
    }

    await fs.mkdir(path.dirname(finalPath), { recursive: true });
    await fs.writeFile(finalPath, Buffer.from(data));
    return finalPath;
  }

  async kill(): Promise<void> {
    if (!this.sessionId) return;
    await fetch(`${this.gridUrl}/api/sessions/${this.sessionId}`, {
      method: "DELETE",
      headers: this.headers,
      signal: AbortSignal.timeout(10_000),
    });
  }
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function toSnakeCase(key: string): string {
  return key.replace(/[A-Z]/g, (m) => "_" + m.toLowerCase());
}
