import fs from "node:fs";
import path from "node:path";
import http from "node:http";
import https from "node:https";

const [dir, port, name] = process.argv.slice(2);
const server = https.createServer({
  key: fs.readFileSync(path.join(dir, "key.pem")),
  cert: fs.readFileSync(path.join(dir, "cert.pem")),
}, (request, response) => {
  const upstream = http.request({
    hostname: "127.0.0.1", port: Number(port), path: request.url, method: request.method,
    headers: { ...request.headers, host: name, "x-forwarded-proto": "https" },
  }, (reply) => {
    response.writeHead(reply.statusCode, reply.headers);
    reply.pipe(response);
  });
  upstream.on("error", () => response.writeHead(502).end());
  request.pipe(upstream);
});
server.listen(0, "127.0.0.1", () => fs.writeFileSync(path.join(dir, "port"), String(server.address().port)));
