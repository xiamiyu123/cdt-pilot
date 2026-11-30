const server = require("server");

const PREFIX = "/api/plugin/cdt-pilot";

function sendJSON(res, code, obj) {
  res.statusCode = code;
  res.setHeader("Content-Type", "application/json; charset=utf-8");
  res.end(JSON.stringify(obj));
}

function getPluginConfig() {
  try {
    const val = typeof server.getConfig === "function" ? server.getConfig() : {};
    return Promise.resolve(val).then((cfg) => ({
      backendUrl: String((cfg && cfg.backendUrl) || "http://127.0.0.1:43210").replace(/\/+$/, ""),
      pluginToken: String((cfg && cfg.pluginToken) || "").trim(),
    }));
  } catch (_) {
    return Promise.resolve({ backendUrl: "http://127.0.0.1:43210", pluginToken: "" });
  }
}

function proxyToPilot(req, res) {
  const ctx = req.context || {};
  if (ctx.role !== "admin") {
    sendJSON(res, 403, { status: "error", message: "Admin authentication required" });
    return;
  }

  const fullUrl = String(req.url || req.path || PREFIX + "/");
  const qIdx = fullUrl.indexOf("?");
  const rawPath = qIdx >= 0 ? fullUrl.slice(0, qIdx) : fullUrl;
  const rawQuery = qIdx >= 0 ? fullUrl.slice(qIdx) : req.rawQuery ? "?" + req.rawQuery : "";

  // Redirect exact /api/plugin/cdt-pilot -> /api/plugin/cdt-pilot/ so relative ./assets/* paths resolve properly.
  if (rawPath === PREFIX) {
    res.statusCode = 302;
    res.setHeader("Location", PREFIX + "/" + rawQuery);
    res.end();
    return;
  }

  getPluginConfig()
    .then(({ backendUrl, pluginToken }) => {
      if (!pluginToken) {
        sendJSON(res, 503, {
          status: "error",
          message: "CDT-Pilot pluginToken is not configured. Please set pluginToken in Komari Plugin settings to match CDT_PLUGIN_TOKEN.",
        });
        return;
      }
      let targetPath = rawPath.replace(/^\/api\/plugin\/cdt-pilot/, "") || "/";
      if (!targetPath.startsWith("/")) {
        targetPath = "/" + targetPath;
      }
      const targetUrl = backendUrl + targetPath + rawQuery;

      const headers = {};
      const inHeaders = req.headers || {};
      let origHost = "";
      for (const key of Object.keys(inHeaders)) {
        const lower = key.toLowerCase();
        if (lower === "host") {
          const hv = inHeaders[key];
          origHost = Array.isArray(hv) ? hv[0] : String(hv);
          continue;
        }
        // Strip spoofable/hop-by-hop headers (especially client-supplied X-Plugin-Token & X-Forwarded-For).
        if (
          lower === "accept-encoding" ||
          lower === "content-length" ||
          lower === "connection" ||
          lower === "x-plugin-token" ||
          lower === "x-forwarded-for"
        ) {
          continue;
        }
        const v = inHeaders[key];
        headers[key] = Array.isArray(v) ? v.join(", ") : String(v);
      }
      if (origHost) {
        headers["X-Forwarded-Host"] = origHost;
      }
      if (ctx.remote_ip) {
        headers["X-Forwarded-For"] = String(ctx.remote_ip);
      }
      if (pluginToken) {
        headers["X-Plugin-Token"] = pluginToken;
      }

      const method = String(req.method || "GET").toUpperCase();
      const init = { method, headers, redirect: "manual" };
      if (req.body !== undefined && req.body !== null && method !== "GET" && method !== "HEAD") {
        if (typeof req.body === "string" || req.body instanceof Uint8Array || req.body instanceof ArrayBuffer) {
          init.body = req.body;
        } else {
          init.body = JSON.stringify(req.body);
        }
      }

      return fetch(targetUrl, init).then((upstream) =>
        upstream.arrayBuffer().then((buf) => {
          const setCookies = typeof upstream.headers.getSetCookie === "function" ? upstream.headers.getSetCookie() : [];
          const fallbackCookies = [];

          upstream.headers.forEach((value, name) => {
            const lower = name.toLowerCase();
            if (lower === "transfer-encoding" || lower === "content-length" || lower === "connection") {
              return;
            }
            if (lower === "set-cookie") {
              if (setCookies.length === 0) fallbackCookies.push(value);
              return;
            }
            if (lower === "location" && typeof value === "string" && value.startsWith("/") && !value.startsWith(PREFIX)) {
              res.setHeader(name, PREFIX + value);
              return;
            }
            res.setHeader(name, value);
          });

          const allCookies = setCookies.length > 0 ? setCookies : fallbackCookies;
          if (allCookies.length === 1) {
            res.setHeader("Set-Cookie", allCookies[0]);
          } else if (allCookies.length > 1) {
            res.setHeader("Set-Cookie", allCookies);
          }

          res.statusCode = upstream.status || 200;
          const bytes = new Uint8Array(buf);
          if (bytes.byteLength > 0 && method !== "HEAD") {
            res.write(bytes);
          }
          res.end();
        })
      );
    })
    .catch((err) => {
      sendJSON(res, 502, {
        status: "error",
        message: "CDT-Pilot proxy error: " + (err && err.message ? err.message : String(err)),
      });
    });
}

for (const method of ["GET", "HEAD", "OPTIONS", "POST", "PUT", "PATCH", "DELETE"]) {
  server.route(method, PREFIX, proxyToPilot);
  server.route(method, PREFIX + "/*filepath", proxyToPilot);
}
