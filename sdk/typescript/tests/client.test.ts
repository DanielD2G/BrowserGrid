import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { BrowserGrid } from "../src/client";
import { WaitTimeoutError, BrowserGridError } from "../src/errors";

const mockFetch = vi.fn();
vi.stubGlobal("fetch", mockFetch);

function okResponse(overrides: Record<string, unknown> = {}) {
  return new Response(
    JSON.stringify({
      id: "sess-123",
      ws_endpoint: "ws://localhost:9090/ws?session_id=sess-123",
      browser_type: "camoufox",
      created_at: "2026-03-01T00:00:00Z",
      ...overrides,
    }),
    { status: 201, headers: { "Content-Type": "application/json" } },
  );
}

function capacityResponse() {
  return new Response(
    JSON.stringify({ error: "max workers reached (2): pool at capacity" }),
    { status: 503, headers: { "Content-Type": "application/json" } },
  );
}

describe("BrowserGrid", () => {
  beforeEach(() => {
    mockFetch.mockReset();
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  describe("configure", () => {
    it("returns this for chaining", () => {
      const grid = new BrowserGrid();
      expect(grid.configure({ os: "windows" })).toBe(grid);
    });

    it("converts camelCase to snake_case in API request", async () => {
      mockFetch.mockResolvedValueOnce(okResponse());
      const grid = new BrowserGrid();
      await grid.configure({ browserType: "chromium", blockImages: true }).getWs();

      const body = JSON.parse(mockFetch.mock.calls[0][1].body);
      expect(body.browser_type).toBe("chromium");
      expect(body.block_images).toBe(true);
      expect(body.browserType).toBeUndefined();
      expect(body.blockImages).toBeUndefined();
    });

    it("does not send wait/waitTimeout to server", async () => {
      mockFetch.mockResolvedValueOnce(okResponse());
      const grid = new BrowserGrid();
      await grid.configure({ os: "windows", wait: false, waitTimeout: 10 }).getWs();

      const body = JSON.parse(mockFetch.mock.calls[0][1].body);
      expect(body.wait).toBeUndefined();
      expect(body.wait_timeout).toBeUndefined();
      expect(body.os).toBe("windows");
    });

    it("strips undefined values from config", async () => {
      mockFetch.mockResolvedValueOnce(okResponse());
      const grid = new BrowserGrid();
      await grid.configure({ os: "windows", headless: undefined }).getWs();

      const body = JSON.parse(mockFetch.mock.calls[0][1].body);
      expect(body.os).toBe("windows");
      expect(body).not.toHaveProperty("headless");
    });
  });

  describe("retry on 503", () => {
    it("retries then succeeds", async () => {
      mockFetch
        .mockResolvedValueOnce(capacityResponse())
        .mockResolvedValueOnce(capacityResponse())
        .mockResolvedValueOnce(okResponse());

      const grid = new BrowserGrid();
      grid.configure({ wait: true, waitTimeout: 30 });

      const promise = grid.getWs();
      await vi.advanceTimersByTimeAsync(1000);
      await vi.advanceTimersByTimeAsync(2000);
      const ws = await promise;

      expect(ws).toBe("ws://localhost:9090/ws?session_id=sess-123");
      expect(mockFetch).toHaveBeenCalledTimes(3);
    });

    it("raises immediately with wait=false", async () => {
      mockFetch.mockResolvedValueOnce(capacityResponse());

      const grid = new BrowserGrid();
      grid.configure({ wait: false });

      await expect(grid.getWs()).rejects.toThrow(BrowserGridError);
      expect(mockFetch).toHaveBeenCalledTimes(1);
    });

    it("throws WaitTimeoutError after deadline", async () => {
      mockFetch.mockImplementation(() =>
        Promise.resolve(
          new Response(
            JSON.stringify({ error: "at capacity" }),
            { status: 503, headers: { "Content-Type": "application/json" } },
          ),
        ),
      );

      const grid = new BrowserGrid();
      grid.configure({ wait: true, waitTimeout: 2 });

      const promise = grid.getWs();
      const resultPromise = promise.catch((e: unknown) => e);
      await vi.advanceTimersByTimeAsync(3000);
      const error = await resultPromise;
      expect(error).toBeInstanceOf(WaitTimeoutError);
    });
  });

  describe("getSession", () => {
    it("returns SessionResult with camelCase fields", async () => {
      mockFetch.mockResolvedValueOnce(
        okResponse({
          id: "sess-456",
          ws_endpoint: "ws://localhost:9090/ws?session_id=sess-456",
          browser_type: "chromium",
          context_options: { user_agent: "Mozilla/5.0..." },
          init_scripts: ["Object.defineProperty(...)"],
        }),
      );

      const grid = new BrowserGrid();
      const session = await grid.configure({ browserType: "chromium" }).getSession();

      expect(session.id).toBe("sess-456");
      expect(session.wsEndpoint).toBe("ws://localhost:9090/ws?session_id=sess-456");
      expect(session.browserType).toBe("chromium");
      expect(session.contextOptions).toEqual({ user_agent: "Mozilla/5.0..." });
      expect(session.initScripts).toEqual(["Object.defineProperty(...)"]);
    });

    it("defaults browserType to camoufox when missing", async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({ id: "sess-1", ws_endpoint: "ws://localhost/ws" }),
          { status: 201 },
        ),
      );

      const grid = new BrowserGrid();
      const session = await grid.getSession();
      expect(session.browserType).toBe("camoufox");
      expect(session.contextOptions).toEqual({});
      expect(session.initScripts).toEqual([]);
    });
  });

  describe("getWs", () => {
    it("returns just the ws_endpoint string", async () => {
      mockFetch.mockResolvedValueOnce(okResponse());

      const grid = new BrowserGrid();
      const ws = await grid.getWs();
      expect(ws).toBe("ws://localhost:9090/ws?session_id=sess-123");
    });
  });

  describe("kill", () => {
    it("sends DELETE request for active session", async () => {
      mockFetch
        .mockResolvedValueOnce(okResponse())
        .mockResolvedValueOnce(new Response("{}", { status: 200 }));

      const grid = new BrowserGrid();
      await grid.getWs();
      await grid.kill();

      expect(mockFetch).toHaveBeenCalledTimes(2);
      const [url, opts] = mockFetch.mock.calls[1];
      expect(url).toBe("http://localhost:9090/api/sessions/sess-123");
      expect(opts.method).toBe("DELETE");
    });

    it("does nothing when no active session", async () => {
      const grid = new BrowserGrid();
      await grid.kill();
      expect(mockFetch).not.toHaveBeenCalled();
    });
  });

  describe("auth header", () => {
    it("sends Bearer token when apiKey provided", async () => {
      mockFetch.mockResolvedValueOnce(okResponse());

      const grid = new BrowserGrid("http://localhost:9090", "my-secret");
      await grid.getWs();

      const headers = mockFetch.mock.calls[0][1].headers;
      expect(headers.Authorization).toBe("Bearer my-secret");
    });

    it("sends no auth header when no apiKey", async () => {
      mockFetch.mockResolvedValueOnce(okResponse());

      const grid = new BrowserGrid();
      await grid.getWs();

      const headers = mockFetch.mock.calls[0][1].headers;
      expect(headers.Authorization).toBeUndefined();
    });
  });

  describe("listDownloads", () => {
    it("returns file list for active session", async () => {
      const files = [{ name: "report.pdf", size: 1024, modified: "2026-03-01T00:00:00Z" }];
      mockFetch
        .mockResolvedValueOnce(okResponse())
        .mockResolvedValueOnce(
          new Response(JSON.stringify({ files, count: 1 }), { status: 200 }),
        );

      const grid = new BrowserGrid();
      await grid.getWs();
      const result = await grid.listDownloads();

      expect(result).toEqual(files);
      const [url] = mockFetch.mock.calls[1];
      expect(url).toBe("http://localhost:9090/api/sessions/sess-123/downloads");
    });

    it("throws when no session id available", async () => {
      const grid = new BrowserGrid();
      await expect(grid.listDownloads()).rejects.toThrow("No sessionId provided");
    });

    it("accepts explicit session id", async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify({ files: [], count: 0 }), { status: 200 }),
      );

      const grid = new BrowserGrid();
      await grid.listDownloads("explicit-id");

      const [url] = mockFetch.mock.calls[0];
      expect(url).toBe("http://localhost:9090/api/sessions/explicit-id/downloads");
    });
  });

  describe("error handling", () => {
    it("throws BrowserGridError with server error message", async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({ error: "invalid browser_type" }),
          { status: 400 },
        ),
      );

      const grid = new BrowserGrid();
      grid.configure({ wait: false });

      await expect(grid.getWs()).rejects.toThrow("invalid browser_type");
    });

    it("falls back to HTTP status when no error field", async () => {
      mockFetch.mockResolvedValueOnce(new Response("", { status: 401 }));

      const grid = new BrowserGrid();
      grid.configure({ wait: false });

      await expect(grid.getWs()).rejects.toThrow("HTTP 401");
    });
  });

  describe("custom grid URL", () => {
    it("strips trailing slashes", async () => {
      mockFetch.mockResolvedValueOnce(okResponse());

      const grid = new BrowserGrid("http://my-grid:8080///");
      await grid.getWs();

      const [url] = mockFetch.mock.calls[0];
      expect(url).toBe("http://my-grid:8080/api/sessions");
    });
  });
});
