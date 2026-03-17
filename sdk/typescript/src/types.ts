import type { BrowserContext } from "playwright-core";

export type BrowserType = "camoufox" | "chromium" | "firefox" | "lightpanda";
export type OSType = "windows" | "macos" | "linux";

export interface SessionConfig {
  /** Target OS for fingerprint generation */
  os?: OSType;
  /** Run browser in headless mode */
  headless?: boolean;
  /** Proxy server URL (http://, https://, socks5://) */
  proxyServer?: string;
  /** Proxy authentication username */
  proxyUsername?: string;
  /** Proxy authentication password */
  proxyPassword?: string;
  /** Auto-set timezone/locale from IP geolocation */
  geoip?: boolean;
  /** BCP 47 locale string (e.g., "en-US") */
  locale?: string;
  /** Block image loading */
  blockImages?: boolean;
  /** Block WebRTC to prevent IP leaks */
  blockWebrtc?: boolean;
  /** Enable human-like mouse/keyboard timing */
  humanize?: boolean;
  /** Browser engine to use */
  browserType?: BrowserType;
  /** Persistent context identifier for fingerprint + cookie reuse */
  contextKey?: string;
  /** Whether to retry on 503 (pool at capacity). Default: true */
  wait?: boolean;
  /** Maximum seconds to wait for an available slot. Default: 300 */
  waitTimeout?: number;
}

export interface SessionResult {
  /** Session UUID */
  id: string;
  /** WebSocket endpoint URL for Playwright connection */
  wsEndpoint: string;
  /** Browser type used for this session */
  browserType: string;
  /** Playwright-compatible context options (user_agent, viewport, etc.) */
  contextOptions: Record<string, unknown>;
  /** JavaScript init scripts for fingerprint injection */
  initScripts: string[];
  /** Whether this session uses CDP (Chrome DevTools Protocol) directly */
  cdp?: boolean;
}

export interface DownloadFileInfo {
  name: string;
  size: number;
  modified: string;
}

export interface GridConnection {
  /** The Playwright BrowserContext with fingerprint applied */
  context: BrowserContext;
  /** Close the connection, save state, and destroy the session */
  close(): Promise<void>;
  /** Implements Symbol.asyncDispose for `await using` */
  [Symbol.asyncDispose](): Promise<void>;
}
