/**
 * Integration tests for the TypeScript BrowserGrid SDK.
 *
 * Requires a running grid server:
 *   MAX_WORKERS=2 docker compose up -d
 *   cd sdk/typescript && npx tsx tests/integration.test.ts
 */

const GRID_URL = process.env.GRID_URL || "http://localhost:9090";
const API_KEY = process.env.API_KEY || undefined;

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

async function api(path: string, opts: RequestInit = {}): Promise<Response> {
  const headers: Record<string, string> = { ...opts.headers as Record<string, string> };
  if (API_KEY) headers["Authorization"] = `Bearer ${API_KEY}`;
  return fetch(`${GRID_URL}${path}`, { ...opts, headers });
}

async function stats() {
  const r = await api("/api/stats");
  return r.json() as Promise<Record<string, number>>;
}

async function destroySession(sid: string) {
  await api(`/api/sessions/${sid}`, { method: "DELETE" });
}

async function cleanupAll() {
  const r = await api("/api/sessions");
  const data = await r.json() as { sessions?: { id: string }[] };
  for (const s of data.sessions || []) {
    await destroySession(s.id);
  }
  await sleep(1000);
}

async function waitForServer() {
  console.log("Waiting for grid server...");
  for (let i = 0; i < 30; i++) {
    try {
      const r = await fetch(`${GRID_URL}/api/health`, { signal: AbortSignal.timeout(5000) });
      if (r.ok) {
        console.log("  Server is ready.");
        return;
      }
    } catch {
      // not ready yet
    }
    await sleep(2000);
  }
  console.error("  ERROR: Server not reachable after 60s");
  process.exit(1);
}

function sleep(ms: number): Promise<void> {
  return new Promise((r) => setTimeout(r, ms));
}

// ---------------------------------------------------------------------------
// Dynamic import of the SDK (so we test the actual source)
// ---------------------------------------------------------------------------

async function loadSDK() {
  const { BrowserGrid, BrowserGridError, WaitTimeoutError } = await import("../src/index");
  return { BrowserGrid, BrowserGridError, WaitTimeoutError };
}

// ---------------------------------------------------------------------------
// Test 1: Session creation and getSession()
// ---------------------------------------------------------------------------

async function testSessionCreation() {
  console.log("\n=== Test 1: Session creation via getSession() ===");
  await cleanupAll();

  const { BrowserGrid } = await loadSDK();
  const grid = new BrowserGrid(GRID_URL, API_KEY);
  const session = await grid.configure({ os: "windows" }).getSession();

  assert(session.id, "Session should have an id");
  assert(session.wsEndpoint.includes("session_id="), "wsEndpoint should contain session_id");
  assert(session.browserType === "camoufox", `Expected camoufox, got ${session.browserType}`);
  console.log(`  Session created: ${session.id}`);
  console.log(`  WS endpoint: ${session.wsEndpoint}`);
  console.log(`  Browser type: ${session.browserType}`);

  await grid.kill();

  const st = await stats();
  assert(st.active_sessions === 0, `Expected 0 active, got ${st.active_sessions}`);
  console.log("  PASSED");
}

// ---------------------------------------------------------------------------
// Test 2: getWs() returns WebSocket URL
// ---------------------------------------------------------------------------

async function testGetWs() {
  console.log("\n=== Test 2: getWs() returns WebSocket URL ===");
  await cleanupAll();

  const { BrowserGrid } = await loadSDK();
  const grid = new BrowserGrid(GRID_URL, API_KEY);
  const ws = await grid.configure({ browserType: "chromium", os: "windows" }).getWs();

  assert(ws.startsWith("ws://"), `Expected ws:// URL, got ${ws}`);
  assert(ws.includes("session_id="), "URL should contain session_id");
  console.log(`  WS URL: ${ws}`);

  await grid.kill();
  console.log("  PASSED");
}

// ---------------------------------------------------------------------------
// Test 3: 503 when pool is full + wait=false raises immediately
// ---------------------------------------------------------------------------

async function test503OnCapacity() {
  console.log("\n=== Test 3: 503 when pool full, wait=false raises ===");
  await cleanupAll();

  const st = await stats();
  if (st.max_workers > 5) {
    console.log(`  SKIPPED (MAX_WORKERS=${st.max_workers}, need <=5 to test capacity)`);
    return;
  }

  const { BrowserGrid, BrowserGridError } = await loadSDK();
  const grids: InstanceType<typeof BrowserGrid>[] = [];

  // Fill the pool
  for (let i = 0; i < st.max_workers; i++) {
    const grid = new BrowserGrid(GRID_URL, API_KEY);
    await grid.configure({ os: "windows" }).getSession();
    grids.push(grid);
    console.log(`  Session ${i + 1} created`);
  }

  const st2 = await stats();
  assert(st2.available_slots === 0, `Expected 0 available, got ${st2.available_slots}`);

  // Next session with wait=false should throw immediately
  const gridExtra = new BrowserGrid(GRID_URL, API_KEY);
  try {
    await gridExtra.configure({ os: "windows", wait: false }).getWs();
    assert(false, "Should have thrown!");
  } catch (e) {
    assert(e instanceof BrowserGridError, `Expected BrowserGridError, got ${(e as Error).constructor.name}`);
    assert((e as BrowserGridError).statusCode === 503, `Expected 503, got ${(e as BrowserGridError).statusCode}`);
    console.log(`  Correctly rejected with 503: ${(e as Error).message}`);
  }

  for (const g of grids) await g.kill();
  console.log("  PASSED");
}

// ---------------------------------------------------------------------------
// Test 4: wait=true retries until slot opens
// ---------------------------------------------------------------------------

async function testWaitTrue() {
  console.log("\n=== Test 4: wait=true retries until slot opens ===");
  await cleanupAll();

  const st = await stats();
  if (st.max_workers > 5) {
    console.log(`  SKIPPED (MAX_WORKERS=${st.max_workers}, need <=5 to test wait)`);
    return;
  }

  const { BrowserGrid } = await loadSDK();
  const grids: InstanceType<typeof BrowserGrid>[] = [];

  // Fill the pool
  for (let i = 0; i < st.max_workers; i++) {
    const grid = new BrowserGrid(GRID_URL, API_KEY);
    await grid.configure({ os: "windows" }).getSession();
    grids.push(grid);
  }
  console.log(`  Pool full (${st.max_workers} sessions)`);

  // Start waiting session
  const gridWait = new BrowserGrid(GRID_URL, API_KEY);
  const waitPromise = gridWait.configure({ os: "windows", wait: true, waitTimeout: 30 }).getSession();
  console.log("  Waiting session started...");

  // Free a slot after 3 seconds
  await sleep(3000);
  console.log("  Destroying first session to free slot...");
  await grids[0].kill();

  const s3 = await waitPromise;
  console.log(`  Waiting session succeeded: ${s3.id}`);

  for (let i = 1; i < grids.length; i++) await grids[i].kill();
  await gridWait.kill();
  console.log("  PASSED");
}

// ---------------------------------------------------------------------------
// Test 5: Multiple browser types
// ---------------------------------------------------------------------------

async function testBrowserTypes() {
  console.log("\n=== Test 5: Multiple browser types ===");
  await cleanupAll();

  const { BrowserGrid } = await loadSDK();

  for (const bt of ["camoufox", "chromium", "firefox", "lightpanda"] as const) {
    const grid = new BrowserGrid(GRID_URL, API_KEY);
    const session = await grid.configure({ browserType: bt, os: "windows" }).getSession();
    assert(session.browserType === bt, `Expected ${bt}, got ${session.browserType}`);
    console.log(`  ${bt}: ${session.id} ✓`);
    await grid.kill();
    await sleep(500);
  }
  console.log("  PASSED");
}

// ---------------------------------------------------------------------------
// Test 5b: Lightpanda CDP connect
// ---------------------------------------------------------------------------

async function testLightpandaConnect() {
  console.log("\n=== Test 5b: Lightpanda CDP connect ===");
  await cleanupAll();

  const { BrowserGrid } = await loadSDK();
  const grid = new BrowserGrid(GRID_URL, API_KEY);

  // Check if lightpanda is available
  const session = await grid.configure({ browserType: "lightpanda" as any, wait: false }).getSession().catch(() => null);
  if (!session) {
    console.log("  SKIPPED (lightpanda not available on this grid)");
    return;
  }
  assert(session.browserType === "lightpanda", `Expected lightpanda, got ${session.browserType}`);
  assert(session.cdp === true, "Expected cdp=true for lightpanda sessions");
  console.log(`  Session created: ${session.id}, cdp=${session.cdp}`);
  await grid.kill();
  await sleep(500);

  // Test actual browser connect
  const grid2 = new BrowserGrid(GRID_URL, API_KEY);
  const conn = await grid2.configure({ browserType: "lightpanda" as any }).connect();

  try {
    const page = await conn.context.newPage();
    await page.goto("https://example.com", { timeout: 30000 });
    const title = await page.title();
    console.log(`  Page title: "${title}"`);
    assert(title.includes("Example"), `Unexpected title: ${title}`);
  } finally {
    await conn.close();
  }

  const st = await stats();
  assert(st.active_sessions === 0, `Expected 0 active after close, got ${st.active_sessions}`);
  console.log("  PASSED");
}

// ---------------------------------------------------------------------------
// Test 6: connect() with Playwright — full browser automation
// ---------------------------------------------------------------------------

async function testPlaywrightConnect() {
  console.log("\n=== Test 6: connect() with Playwright ===");
  await cleanupAll();

  const { BrowserGrid } = await loadSDK();
  const grid = new BrowserGrid(GRID_URL, API_KEY);
  const conn = await grid.configure({ browserType: "chromium", os: "windows" }).connect();

  try {
    const page = await conn.context.newPage();
    await page.goto("https://example.com", { timeout: 30000 });
    const title = await page.title();
    console.log(`  Page title: "${title}"`);
    assert(title.includes("Example"), `Unexpected title: ${title}`);

    // Verify fingerprint init scripts are applied
    const ua = await page.evaluate(() => navigator.userAgent);
    console.log(`  User-Agent: ${ua.substring(0, 80)}...`);
    assert(ua.length > 0, "User-Agent should not be empty");
  } finally {
    await conn.close();
  }

  const st = await stats();
  assert(st.active_sessions === 0, `Expected 0 active after close, got ${st.active_sessions}`);
  console.log("  PASSED");
}

// ---------------------------------------------------------------------------
// Test 7: kill() destroys session
// ---------------------------------------------------------------------------

async function testKillDestroysSession() {
  console.log("\n=== Test 7: kill() destroys session ===");
  await cleanupAll();

  const { BrowserGrid } = await loadSDK();
  const grid = new BrowserGrid(GRID_URL, API_KEY);
  const session = await grid.configure({ os: "windows" }).getSession();

  let st = await stats();
  assert(st.active_sessions === 1, `Expected 1 active, got ${st.active_sessions}`);

  await grid.kill();
  await sleep(500);

  st = await stats();
  assert(st.active_sessions === 0, `Expected 0 active after kill, got ${st.active_sessions}`);
  console.log("  PASSED");
}

// ---------------------------------------------------------------------------
// Test 8: CreepJS fingerprint test
// ---------------------------------------------------------------------------

async function testCreepJS() {
  console.log("\n=== Test 8: CreepJS fingerprint detection ===");
  await cleanupAll();

  const { BrowserGrid } = await loadSDK();

  for (const bt of ["camoufox", "chromium"] as const) {
    const grid = new BrowserGrid(GRID_URL, API_KEY);
    const conn = await grid.configure({ browserType: bt, os: "windows" }).connect();

    try {
      const page = await conn.context.newPage();
      console.log(`  [${bt}] Navigating to CreepJS...`);
      await page.goto("https://abrahamjuliot.github.io/creepjs/", {
        timeout: 60000,
        waitUntil: "domcontentloaded",
      });

      // Wait for CreepJS to compute its results
      console.log(`  [${bt}] Waiting for CreepJS analysis (45s)...`);
      await sleep(45000);

      // Verify page loaded and has fingerprint data
      const title = await page.title();
      console.log(`  [${bt}] Page title: "${title}"`);
      assert(title.toLowerCase().includes("creep"), `CreepJS page didn't load: ${title}`);

      // Extract the trust score / grade if available
      const grade = await page.evaluate(() => {
        const el = document.querySelector("#fingerprint-data .grade, .trust-score, [class*='grade'], [class*='trust']");
        return el?.textContent?.trim() || null;
      });
      if (grade) {
        console.log(`  [${bt}] CreepJS grade: ${grade}`);
      }

      // Check that navigator properties are spoofed
      const nav = await page.evaluate(() => ({
        userAgent: navigator.userAgent,
        platform: navigator.platform,
        hardwareConcurrency: navigator.hardwareConcurrency,
        language: navigator.language,
      }));
      console.log(`  [${bt}] UA: ${nav.userAgent.substring(0, 70)}...`);
      console.log(`  [${bt}] Platform: ${nav.platform}, Cores: ${nav.hardwareConcurrency}, Lang: ${nav.language}`);
      assert(nav.userAgent.length > 0, "User-Agent should be set");
      assert(nav.platform.length > 0, "Platform should be set");

      // Take screenshot for manual inspection
      const fs = await import("node:fs/promises");
      const screenshotDir = new URL("../screenshots", import.meta.url).pathname;
      await fs.mkdir(screenshotDir, { recursive: true });
      const screenshotPath = `${screenshotDir}/creepjs-${bt}.png`;
      await page.screenshot({ path: screenshotPath, fullPage: true });
      console.log(`  [${bt}] Screenshot: ${screenshotPath}`);
    } finally {
      await conn.close();
    }
  }
  console.log("  PASSED");
}

// ---------------------------------------------------------------------------
// Test 9: BrowserLeaks fingerprint test
// ---------------------------------------------------------------------------

async function testBrowserLeaks() {
  console.log("\n=== Test 9: BrowserLeaks fingerprint detection ===");
  await cleanupAll();

  const { BrowserGrid } = await loadSDK();

  for (const bt of ["camoufox", "chromium"] as const) {
    const grid = new BrowserGrid(GRID_URL, API_KEY);
    const conn = await grid.configure({ browserType: bt, os: "windows" }).connect();

    try {
      const page = await conn.context.newPage();
      console.log(`  [${bt}] Navigating to BrowserLeaks JavaScript...`);
      await page.goto("https://browserleaks.com/javascript", {
        timeout: 60000,
        waitUntil: "domcontentloaded",
      });

      console.log(`  [${bt}] Waiting for BrowserLeaks analysis (15s)...`);
      await sleep(15000);

      const title = await page.title();
      console.log(`  [${bt}] Page title: "${title}"`);
      assert(title.toLowerCase().includes("browser") || title.toLowerCase().includes("leak"),
        `BrowserLeaks page didn't load: ${title}`);

      // Extract key JS properties that BrowserLeaks reports
      const jsProps = await page.evaluate(() => ({
        userAgent: navigator.userAgent,
        platform: navigator.platform,
        hardwareConcurrency: navigator.hardwareConcurrency,
        deviceMemory: (navigator as any).deviceMemory,
        language: navigator.language,
        languages: navigator.languages?.join(", "),
        cookieEnabled: navigator.cookieEnabled,
        doNotTrack: navigator.doNotTrack,
        screenWidth: screen.width,
        screenHeight: screen.height,
        colorDepth: screen.colorDepth,
        timezoneOffset: new Date().getTimezoneOffset(),
        timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
      }));

      console.log(`  [${bt}] Screen: ${jsProps.screenWidth}x${jsProps.screenHeight}, Depth: ${jsProps.colorDepth}`);
      console.log(`  [${bt}] Timezone: ${jsProps.timezone} (offset: ${jsProps.timezoneOffset})`);
      console.log(`  [${bt}] Language: ${jsProps.language}, Languages: ${jsProps.languages}`);
      console.log(`  [${bt}] Cores: ${jsProps.hardwareConcurrency}, Memory: ${jsProps.deviceMemory}GB`);

      // Verify fingerprint properties are reasonable (not defaults)
      assert(jsProps.screenWidth > 0, "Screen width should be > 0");
      assert(jsProps.screenHeight > 0, "Screen height should be > 0");
      assert(jsProps.hardwareConcurrency > 0, "Hardware concurrency should be > 0");
      assert(jsProps.timezone.length > 0, "Timezone should be set");

      // Take screenshot for manual inspection
      const fs = await import("node:fs/promises");
      const screenshotDir = new URL("../screenshots", import.meta.url).pathname;
      await fs.mkdir(screenshotDir, { recursive: true });
      const screenshotPath = `${screenshotDir}/browserleaks-${bt}.png`;
      await page.screenshot({ path: screenshotPath, fullPage: true });
      console.log(`  [${bt}] Screenshot: ${screenshotPath}`);
    } finally {
      await conn.close();
    }
  }
  console.log("  PASSED");
}

// ---------------------------------------------------------------------------
// Assertion helper
// ---------------------------------------------------------------------------

function assert(condition: unknown, message: string): asserts condition {
  if (!condition) throw new Error(`Assertion failed: ${message}`);
}

// ---------------------------------------------------------------------------
// Main
// ---------------------------------------------------------------------------

async function main() {
  await waitForServer();

  const tests = [
    testSessionCreation,
    testGetWs,
    test503OnCapacity,
    testWaitTrue,
    testBrowserTypes,
    testLightpandaConnect,
    testPlaywrightConnect,
    testKillDestroysSession,
    testCreepJS,
    testBrowserLeaks,
  ];

  let passed = 0;
  let failed = 0;

  for (const test of tests) {
    try {
      await test();
      passed++;
    } catch (e) {
      console.error(`  FAILED: ${(e as Error).message}`);
      failed++;
    }
  }

  console.log(`\n${"=".repeat(60)}`);
  console.log(`  Results: ${passed} passed, ${failed} failed out of ${tests.length}`);
  console.log(`${"=".repeat(60)}`);

  await cleanupAll();
  process.exit(failed > 0 ? 1 : 0);
}

main();
