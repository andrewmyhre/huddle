// Throwaway recording proxy for IMM-2057.
// Listens on several ports, each labelled as a "provider", and forwards every
// request to the upstream (Ollama). Logs one JSONL line per request:
// {t, provider, port, method, path, model, auth}. Auth headers are never
// logged by value: only which header was present and a label for the dummy
// token, matched against a small table of the dummy tokens the prototypes use.
//
// Optional model routing (stands in for LiteLLM): with ROUTE=1, a request
// whose model starts with "route-b/" is labelled provider "B-via-router" and
// the prefix is stripped before forwarding.
//
// Usage: node record-proxy.mjs <log.jsonl> A:18401 B:18402 [...]
import http from "node:http";
import fs from "node:fs";

const UPSTREAM = new URL(process.env.UPSTREAM || "http://192.168.77.11:11434");
const out = process.argv[2];
const ports = process.argv.slice(3).map((s) => { const [label, port] = s.split(":"); return { label, port: Number(port) }; });
const fd = fs.openSync(out, "a");
const DUMMY = { "dummy-token-A": "dummy-A", "dummy-token-B": "dummy-B", ollama: "dummy-ollama" };
const authLabel = (h) => {
  const v = h["authorization"] || h["x-api-key"];
  if (!v) return null;
  const tok = String(v).replace(/^Bearer\s+/i, "");
  return { header: h["authorization"] ? "authorization" : "x-api-key", token: DUMMY[tok] || "other" };
};

for (const { label, port } of ports) {
  http.createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      let body = Buffer.concat(chunks);
      let model = null;
      let provider = label;
      try {
        const j = JSON.parse(body.toString("utf8"));
        model = j.model ?? null;
        if (process.env.ROUTE === "1" && typeof model === "string" && model.startsWith("route-b/")) {
          provider = "B-via-router";
          j.model = model.slice("route-b/".length);
          body = Buffer.from(JSON.stringify(j));
        }
      } catch {}
      fs.writeSync(fd, JSON.stringify({ t: new Date().toISOString(), provider, port, method: req.method, path: req.url, model, auth: authLabel(req.headers) }) + "\n");
      const headers = { ...req.headers, host: UPSTREAM.host, "content-length": String(body.length) };
      const up = http.request({ hostname: UPSTREAM.hostname, port: UPSTREAM.port, path: req.url, method: req.method, headers }, (ur) => {
        res.writeHead(ur.statusCode, ur.headers);
        ur.pipe(res);
      });
      up.on("error", (e) => { res.writeHead(502); res.end(String(e)); });
      up.end(body);
    });
  }).listen(port, "127.0.0.1", () => console.error(`proxy ${label} on ${port}`));
}
