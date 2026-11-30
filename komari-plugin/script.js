const server = require("server");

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

  getPluginConfig()
    .then(({ backendUrl, pluginToken }) => {
      const fullUrl = String(req.url || req.path || "/api/plugin/cdt-pilot/");
      const qIdx = fullUrl.indexOf("?");
      const rawPath = qIdx >= 0 ? fullUrl.slice(0, qIdx) : fullUrl;
      const rawQuery = qIdx >= 0 ? fullUrl.slice(qIdx) : req.rawQuery ? "?" + req.rawQuery : "";

      let targetPath = rawPath.replace(/^\/api\/plugin\/cdt-pilot/, "") || "/";
      if (!targetPath.startsWith("/")) {
        targetPath = "/" + targetPath;
      }
      const targetUrl = backendUrl + targetPath + rawQuery;

      const headers = {};
      const inHeaders = req.headers || {};
      for (const key of Object.keys(inHeaders)) {
        const lower = key.toLowerCase();
        if (lower === "host" || lower === "accept-encoding" || lower === "content-length" || lower === "connection") {
          continue;
        }
        const v = inHeaders[key];
        headers[key] = Array.isArray(v) ? v.join(", ") : String(v);
      }
      if (pluginToken) {
        headers["X-Plugin-Token"] = pluginToken;
      }

      const method = String(req.method || "GET").toUpperCase();
      const init = { method, headers, redirect: "manual" };
      if (req.body !== undefined && req.body !== null && method !== "GET" && method !== "HEAD") {
        init.body = typeof req.body === "string" ? req.body : JSON.stringify(req.body);
      }

      return fetch(targetUrl, init).then((upstream) =>
        upstream.arrayBuffer().then((buf) => {
          upstream.headers.forEach((value, name) => {
            const lower = name.toLowerCase();
            if (lower === "transfer-encoding" || lower === "content-length" || lower === "connection") {
              return;
            }
            res.setHeader(name, value);
          });
          res.statusCode = upstream.status || 200;
          const bytes = new Uint8Array(buf);
          if (bytes.byteLength > 0) {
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

for (const method of ["GET", "POST", "PUT", "PATCH", "DELETE"]) {
  server.route(method, "/api/plugin/cdt-pilot", proxyToPilot);
  server.route(method, "/api/plugin/cdt-pilot/*filepath", proxyToPilot);
}
