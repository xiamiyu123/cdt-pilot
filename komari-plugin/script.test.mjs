import assert from "node:assert/strict";
import http from "node:http";
import Module from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));

// 1. Start a real local HTTP backend simulating cdt-pilot
const backend = http.createServer((req, res) => {
  res.writeHead(200, {
    "Content-Type": "application/json",
    "Set-Cookie": ["cdt_session=abc; Path=/; HttpOnly", "cdt_csrf=xyz; Path=/"],
  });
  res.end(JSON.stringify({
    path: req.url,
    method: req.method,
    token: req.headers["x-plugin-token"] || "",
    xff: req.headers["x-forwarded-for"] || "",
  }));
});

await new Promise((resolve) => backend.listen(0, "127.0.0.1", resolve));
const { port } = backend.address();

// 2. Mock Komari's native `server` module (exact Node-style req/res contract from internal/plugin/server.go)
const routes = new Map();
const mockServer = {
  getConfig: () => Promise.resolve({
    backendUrl: `http://127.0.0.1:${port}`,
    pluginToken: "test-loopback-secret",
  }),
  route: (method, routePath, handler) => {
    routes.set(`${method} ${routePath}`, handler);
  },
};

const origLoad = Module._load;
Module._load = function (request, parent, isMain) {
  if (request === "server") return mockServer;
  return origLoad.call(this, request, parent, isMain);
};

const require = Module.createRequire(import.meta.url);
require(path.join(__dirname, "script.js"));
Module._load = origLoad;

function invokeRoute(key, req) {
  const handler = routes.get(key);
  assert.ok(handler, `route ${key} must be registered`);
  return new Promise((resolve, reject) => {
    const headers = {};
    const chunks = [];
    let ended = false;
    const res = {
      statusCode: 200,
      setHeader(k, v) { headers[k.toLowerCase()] = v; },
      getHeader(k) { return headers[k.toLowerCase()]; },
      write(chunk) {
        if (Buffer.isBuffer(chunk)) chunks.push(chunk);
        else if (chunk instanceof Uint8Array) chunks.push(Buffer.from(chunk.buffer, chunk.byteOffset, chunk.byteLength));
        else chunks.push(Buffer.from(String(chunk)));
      },
      end(tail) {
        if (tail) chunks.push(Buffer.from(String(tail)));
        ended = true;
        resolve({ statusCode: res.statusCode, headers, body: Buffer.concat(chunks).toString("utf8") });
      },
    };
    setTimeout(() => { if (!ended) reject(new Error(`route ${key} timed out without calling res.end()`)); }, 3000);
    handler(req, res);
  });
}

// Test A: Unauthenticated / non-admin request MUST return 403
const guestRes = await invokeRoute("GET /api/plugin/cdt-pilot/*filepath", {
  method: "GET",
  url: "/api/plugin/cdt-pilot/api/v1/pilot/session",
  headers: {},
  context: { role: "guest" },
});
assert.equal(guestRes.statusCode, 403, "guest request must be rejected with 403");

// Test B: Exact /api/plugin/cdt-pilot (no trailing slash) MUST 302 redirect to /api/plugin/cdt-pilot/
const noSlashRes = await invokeRoute("GET /api/plugin/cdt-pilot", {
  method: "GET",
  url: "/api/plugin/cdt-pilot?foo=1",
  headers: {},
  context: { role: "admin" },
});
assert.equal(noSlashRes.statusCode, 302, "missing trailing slash must 302 redirect");
assert.equal(noSlashRes.headers["location"], "/api/plugin/cdt-pilot/?foo=1");

// Test C: Admin request strips spoofed X-Plugin-Token / X-Forwarded-For, injects real token, and preserves multiple Set-Cookie headers
const adminRes = await invokeRoute("GET /api/plugin/cdt-pilot/*filepath", {
  method: "GET",
  url: "/api/plugin/cdt-pilot/api/v1/pilot/session?check=1",
  headers: {
    host: "status.example.com",
    "x-plugin-token": "spoofed-evil-token",
    "x-forwarded-for": "1.2.3.4",
  },
  context: { role: "admin", remote_ip: "203.0.113.9" },
});
assert.equal(adminRes.statusCode, 200, `expected 200, got ${adminRes.statusCode}: ${adminRes.body}`);
const parsed = JSON.parse(adminRes.body);
assert.equal(parsed.path, "/api/v1/pilot/session?check=1");
assert.equal(parsed.token, "test-loopback-secret", "spoofed x-plugin-token must be stripped");
assert.equal(parsed.xff, "203.0.113.9", "spoofed x-forwarded-for must be replaced by ctx.remote_ip");
assert.ok(Array.isArray(adminRes.headers["set-cookie"]) && adminRes.headers["set-cookie"].length === 2, "multiple Set-Cookie headers must be preserved");

backend.close();
console.log("PASS komari-plugin/script.test.mjs (guest 403 + trailing-slash 302 + anti-spoof + multi Set-Cookie)");
