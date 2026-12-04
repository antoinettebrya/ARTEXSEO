"use strict";

const { createHash, createHmac } = require("node:crypto");
const { createServer } = require("node:http");
const { createConnection, isIP } = require("node:net");
const fs = require("node:fs");
const path = require("node:path");
const { execFileSync } = require("node:child_process");
const { chromium } = require("playwright");

const configPath = process.argv[2] || "/etc/artexseo-preview/browser.json";
const socket = "/run/artexseo-preview/renderer.sock";
const hash = (body) => createHash("sha256").update(body).digest("hex");
const digest = /^[0-9a-f]{64}$/;
const identifier = /^[a-z0-9][a-z0-9_-]{0,63}$/;
const cssPath = /^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*(?:\/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*)*\.css$/;
const displayFile = /^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*(?:\/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*)*\.(php|css)$/;
const selectorAtom = "(?:[a-z][a-z0-9-]*(?:[.#][a-zA-Z_][a-zA-Z0-9_-]*){0,2}|(?:[.#][a-zA-Z_][a-zA-Z0-9_-]*){1,2})";
const styleSelector = new RegExp(`^${selectorAtom}(?:(?: | > )${selectorAtom}){0,3}$`);
const styleProperty = /^[a-z][a-z-]{0,47}$/;
const viewports = [1440, 412];
const browserAssetPath = /^\/wp-(?:content|includes)\/.+\.(?:css|png|jpe?g|webp|gif|avif|woff2?|ico)$/i;
const pngOutputLimit = 1 << 20;

function requireCondition(ok, message = "invalid request") {
  if (!ok) throw new Error(message);
}

function exactRoute(route) {
  return typeof route === "string" && route.startsWith("/") && route.length <= 768 &&
    !route.includes("//") && !/[?#%\\<>\u0000-\u0020\u007f]/u.test(route) &&
    !route.split("/").some((segment) => segment === "." || segment === "..");
}

function parseOrigin(raw, publicOrigin) {
  const url = new URL(raw);
  requireCondition(url.origin === raw && !url.username && !url.password &&
    (url.protocol === "https:" || !publicOrigin && url.protocol === "http:"));
  return url;
}

function allowedStyle(probe) {
  return probe && typeof probe.selector === "string" && probe.selector.length <= 120 &&
    styleSelector.test(probe.selector) && typeof probe.property === "string" && styleProperty.test(probe.property);
}

function loadConfig(file) {
  const stat = fs.statSync(file);
  requireCondition(stat.isFile() && stat.size <= 64 << 10 && (stat.mode & 0o022) === 0);
  const items = JSON.parse(fs.readFileSync(file, "utf8"));
  requireCondition(Array.isArray(items) && items.length >= 1 && items.length <= 8);
  const sites = new Map();
  for (const item of items) {
    requireCondition(identifier.test(item.site_id) && identifier.test(item.stylesheet) && !sites.has(item.site_id));
    const origin = parseOrigin(item.live_origin, true);
    const preview = parseOrigin(item.preview_origin, false);
    requireCondition(origin.hostname !== preview.hostname && isIP(item.live_address) && isIP(item.preview_address));
    requireCondition(!isIP(origin.hostname) && !isIP(preview.hostname) && path.isAbsolute(item.store_root));
    requireCondition(Array.isArray(item.routes) && item.routes.length >= 1 && item.routes.length <= 512 &&
      item.routes.every(exactRoute) && new Set(item.routes).size === item.routes.length);
    requireCondition(Array.isArray(item.files) && item.files.length >= 1 && item.files.length <= 32 &&
      item.files.every((file) => displayFile.test(file)));
    const keyStat = fs.statSync(item.preview_key_file);
    requireCondition(path.isAbsolute(item.preview_key_file) && keyStat.isFile() &&
      keyStat.size <= 128 && (keyStat.mode & 0o077) === 0);
    const key = fs.readFileSync(item.preview_key_file, "utf8").trim();
    requireCondition(digest.test(key));
    sites.set(item.site_id, { ...item, origin, preview, key: Buffer.from(key, "hex"),
      routes: new Set(item.routes), files: new Set(item.files) });
  }
  return sites;
}

function validatePreview(site, packet) {
  requireCondition(packet.contract_version === "WordPressThemePreview@1" && packet.stylesheet === site.stylesheet &&
    !packet.native_block && !packet.native_elementor && !packet.native_patch &&
    digest.test(packet.candidate_sha256 || "") && digest.test(packet.target_manifest_sha256 || "") &&
    digest.test(packet.source_manifest_sha256 || "") &&
    (!packet.impact_manifest_sha256 || digest.test(packet.impact_manifest_sha256)));
  requireCondition(Array.isArray(packet.routes) && packet.routes.length >= 1 && packet.routes.length <= 12 &&
    packet.routes.every((route) => site.routes.has(route)) && new Set(packet.routes).size === packet.routes.length);
  requireCondition(Array.isArray(packet.changed_files) && packet.changed_files.length >= 1 && packet.changed_files.length <= 4 &&
    packet.changed_files.every((file) => site.files.has(file.path) && digest.test(file.sha256)) &&
    new Set(packet.changed_files.map((file) => file.path)).size === packet.changed_files.length);
  const probes = packet.style_probes || [];
  requireCondition(Array.isArray(probes) && probes.length <= 12 && probes.every(allowedStyle));

  // The central caller gives a generation identity. The mounted mirror is the
  // only source this process reads, and is not writable from the worker.
  const generation = path.join(site.store_root, "versions", packet.target_manifest_sha256);
  requireCondition(packet.candidate_directory === generation && fs.realpathSync(generation) === generation);
  const files = packet.changed_files.map((file) => {
    const real = path.join(generation, file.path);
    const info = fs.statSync(real);
    requireCondition(fs.realpathSync(real) === real && info.isFile() && info.size <= 196608);
    requireCondition(hash(fs.readFileSync(real)) === file.sha256);
    return real;
  });
  return { files, probes };
}

function normalizeAddress(address) {
  return isIP(address) === 6 ? `[${address}]` : address;
}

async function openBrowser(origin, address) {
  const runner = await chromium.launch({ headless: true, chromiumSandbox: false,
    args: ["--disable-background-networking", "--proxy-server=direct://",
      `--host-resolver-rules=MAP ${origin.hostname} ${normalizeAddress(address)},MAP * ~NOTFOUND`] });
  return runner;
}

function previewSignature(site, target) {
  const issued = Math.floor(Date.now() / 1000);
  return `${target}.${issued}.${createHmac("sha256", site.key)
    .update(`artexseo-preview-v1\n${site.site_id}\n${site.stylesheet}\n${target}\n${issued}`).digest("hex")}`;
}

async function openPage(browser, site, origin, route, width, previewTarget) {
  const context = await browser.newContext({ viewport: { width, height: 900 }, deviceScaleFactor: 1,
    javaScriptEnabled: false, serviceWorkers: "block", acceptDownloads: false });
  try {
    await context.route("**/*", async (intercept) => {
      const request = intercept.request();
      const url = new URL(request.url());
      const type = request.resourceType();
      if (url.origin !== origin.origin || !["GET", "HEAD"].includes(request.method()) ||
        (type === "document" ? decodeURIComponent(url.pathname) !== route || url.search !== "" :
          !["image", "stylesheet", "font"].includes(type) || !browserAssetPath.test(url.pathname))) {
        await intercept.abort();
        return;
      }
      const headers = { ...request.headers() };
      if (previewTarget) headers["x-artexseo-preview"] = previewSignature(site, previewTarget);
      await intercept.continue({ headers });
    });
    const page = await context.newPage();
    const styles = new Map();
    page.on("response", (asset) => {
      if (asset.request().resourceType() === "stylesheet" && styles.size < 64) styles.set(asset.url(), asset);
    });
    const response = await page.goto(origin.origin + route, { waitUntil: "load", timeout: 15000 });
    requireCondition(response && response.ok() && response.url() === new URL(route, origin).href, "渲染路由或状态不匹配");
    return { context, page, response, styles };
  } catch (error) {
    await context.close();
    throw error;
  }
}

async function readStyles(page, probes) {
  return page.evaluate((rules) => rules.map(({ selector, property }) => {
    const node = document.querySelector(selector);
    if (!node) return { selector, property, value: "", missing: true };
    let value;
    if (property === "attribute-class") {
      value = [...new Set((node.getAttribute("class") || "").split(/\s+/)
        .filter((token) => token && !token.startsWith("wp-container-")))].sort().join(" ");
    } else if (property === "attribute-style") {
      value = node.getAttribute("style") || "";
    } else {
      value = getComputedStyle(node).getPropertyValue(property).trim();
    }
    return { selector, property, value };
  }), probes);
}

async function stylesheetEvidence(page, response, site, changed) {
  const assets = [];
  const requested = await page.locator('link[rel~="stylesheet"][href]').evaluateAll((links) => links.map((link) => link.href));
  for (const file of changed.filter((change) => cssPath.test(change.path))) {
    const target = `/wp-content/artexseo-preview-assets/${site.stylesheet}/${file.path}`;
    const matches = [...new Set(requested.filter((url) => {
      const resource = new URL(url);
      return resource.origin === site.preview.origin && decodeURIComponent(resource.pathname) === target;
    }))];
    requireCondition(matches.length <= 1, "候选样式资源有多个版本");
    if (matches.length === 0) continue; // It need not apply on every route.
    const result = response.get(matches[0]);
    requireCondition(result && result.ok(), "浏览器未加载候选样式");
    const content = await result.body();
    requireCondition(content.length <= 196608 && hash(content) === file.sha256, "候选样式摘要不符");
    assets.push({ path: file.path, sha256: file.sha256 });
  }
  return assets;
}

function publicHTML(html, site) {
  return html.replaceAll(site.preview.origin, site.origin.origin)
    .replaceAll(`/wp-content/artexseo-preview-assets/${site.stylesheet}/`, `/wp-content/themes/${site.stylesheet}/`);
}

async function preview(site, packet) {
  const checked = validatePreview(site, packet);
  const envelope = { contract_version: packet.contract_version, candidate_sha256: packet.candidate_sha256,
    target_manifest_sha256: packet.target_manifest_sha256, impact_manifest_sha256: packet.impact_manifest_sha256 };
  const php = checked.files.filter((file) => file.endsWith(".php"));
  let staticProof = "styles-only";
  try {
    if (php.length > 0) staticProof = execFileSync("/usr/local/bin/php", [
      path.join(__dirname, "theme-artifact-check.php"), ...php,
    ], { timeout: 5000, maxBuffer: 16384, stdio: ["ignore", "pipe", "ignore"] }).toString();
  } catch {
    return { ...envelope, failures: [{ check: "php_display_scope", detail: "PHP 源码未通过受控展示静态检查" }] };
  }
  const browser = await openBrowser(site.preview, site.preview_address);
  const captures = [];
  let wordpressVersion;
  try {
    for (const route of packet.routes) {
      for (const width of viewports) {
        try {
          const { context, page, response, styles } = await openPage(browser, site, site.preview, route, width, packet.target_manifest_sha256);
          try {
            const version = response.headers()["x-artexseo-preview-wordpress"];
            const templateHash = response.headers()["x-artexseo-preview-template"];
            requireCondition(/^\d+(\.\d+){1,2}$/.test(version || "") && (!wordpressVersion || version === wordpressVersion) &&
              digest.test(templateHash || ""), "WordPress 模板来源或版本未核验");
            wordpressVersion = version;
            const projected = await page.evaluate(() => {
              const main = document.querySelector('main, [role="main"]');
              return { main: main?.textContent?.trim(), overflow: document.documentElement.scrollWidth > innerWidth,
                noindex: [...document.querySelectorAll('meta[name="robots"],meta[name="googlebot"]')]
                  .some((node) => /\bnoindex\b/i.test(node.content)),
                unresolvedLinks: [...document.querySelectorAll("nav a")].some((node) => !node.getAttribute("href")?.trim()) };
            });
            requireCondition(projected.main && !projected.overflow && !projected.noindex && !projected.unresolvedLinks &&
              !/\bnoindex\b/i.test(response.headers()["x-robots-tag"] || ""), "正文、导航、响应式或索引验证失败");
            const html = await response.body();
            requireCondition(html.length <= 384 << 10, "公开页面超过预览限制");
            const screenshot = await page.screenshot({ animations: "disabled", timeout: 10000 });
            requireCondition(screenshot.length <= pngOutputLimit, "截图超过预览限制");
            captures.push({ route, width, template_sha256: templateHash, screenshot: screenshot.toString("base64"),
              public_html: publicHTML(html.toString("utf8"), site), computed_styles: await readStyles(page, checked.probes),
              stylesheets: await stylesheetEvidence(page, styles, site, packet.changed_files) });
          } finally {
            await context.close();
          }
        } catch (error) {
          return { ...envelope, failures: [{ route, check: "render", detail: /^[\p{Script=Han}a-zA-Z0-9、 ，]+$/u.test(error.message) ?
            error.message : "隔离浏览器无法验证候选页面" }] };
        }
      }
    }
    return { ...envelope, wordpress_version: wordpressVersion,
      static_validation_sha256: hash(JSON.stringify([packet.target_manifest_sha256, packet.changed_files, staticProof])),
      checks: ["php_syntax", "php_display_scope", "native_template", "content", "navigation", "indexing"], captures };
  } finally {
    await browser.close();
  }
}

async function publicStyles(site, packet) {
  requireCondition(packet.origin === site.origin.origin && site.routes.has(packet.route) &&
    Array.isArray(packet.frames) && packet.frames.length === 2 &&
    new Set(packet.frames.map((frame) => frame.width)).size === 2 &&
    packet.frames.every((frame) => viewports.includes(frame.width) &&
      Array.isArray(frame.computed_styles) && frame.computed_styles.length >= 1 &&
      frame.computed_styles.length <= 12 && frame.computed_styles.every(allowedStyle)));
  const browser = await openBrowser(site.origin, site.live_address);
  const frames = [];
  try {
    for (const frame of packet.frames) {
      const { context, page } = await openPage(browser, site, site.origin, packet.route, frame.width);
      try {
        frames.push({ width: frame.width, computed_styles: await readStyles(page, frame.computed_styles) });
      } finally {
        await context.close();
      }
    }
  } finally {
    await browser.close();
  }
  return { contract_version: packet.contract_version, site_id: site.site_id, origin: site.origin.origin, route: packet.route, frames };
}

function publicStyleFailure(error) {
  if (!(error instanceof Error)) return "public_style_evidence_unavailable";
  const network = error.message.match(/\bnet::(ERR_[A-Z0-9_]{1,48})\b/u);
  if (network) return network[1];
  if (/\bEAGAIN\b|Resource temporarily unavailable|pthread_create/u.test(error.message)) return "chromium_resource_unavailable";
  if (error.name === "TimeoutError") return "chromium_timeout";
  if (error.message.startsWith("browserType.launch:")) return "chromium_launch_failed";
  if (/^browser\.newContext:|^browserContext\.newPage:/u.test(error.message)) return "chromium_context_failed";
  return "public_style_evidence_unavailable";
}

async function prepareSocket() {
  const uid = process.getuid();
  const dir = fs.lstatSync(path.dirname(socket));
  requireCondition(dir.isDirectory() && dir.uid === uid && (dir.mode & 0o022) === 0,
    "预览套接字目录的所有者或权限无效");
  process.umask(0o077);

  const previous = fs.lstatSync(socket, { throwIfNoEntry: false });
  if (!previous) return;
  requireCondition(previous.isSocket() && previous.uid === uid && (previous.mode & 0o077) === 0,
    "预览套接字所有者、权限或文件类型无效");

  const refused = await new Promise((resolve) => {
    const client = createConnection(socket);
    const finish = (stale) => {
      client.destroy();
      resolve(stale);
    };
    client.once("connect", () => finish(false));
    client.once("error", (error) => finish(error.code === "ECONNREFUSED"));
    client.setTimeout(1000, () => finish(false));
  });
  requireCondition(refused, "预览套接字仍在使用或无法确认状态");

  const current = fs.lstatSync(socket);
  requireCondition(current.isSocket() && current.uid === uid && current.mode === previous.mode &&
    current.dev === previous.dev && current.ino === previous.ino && current.ctimeMs === previous.ctimeMs,
    "预览套接字在检查期间发生变化");
  fs.unlinkSync(socket);
}

async function start(sites) {
  await prepareSocket();
  let busy = false;
  const server = createServer({ requestTimeout: 10000, headersTimeout: 3000 }, async (request, response) => {
    response.setHeader("Cache-Control", "no-store");
    response.setHeader("Content-Type", "application/json");
    if (request.method !== "POST" || request.url !== "/render") {
      response.writeHead(404).end();
      return;
    }
    if (busy) {
      response.writeHead(503).end();
      return;
    }
    busy = true;
    let checkingPublicStyles = false;
    try {
      let length = 0;
      const chunks = [];
      for await (const chunk of request) {
        length += chunk.length;
        requireCondition(length <= 1 << 20);
        chunks.push(chunk);
      }
      const packet = JSON.parse(Buffer.concat(chunks).toString("utf8"));
      const site = sites.get(packet.site_id);
      requireCondition(site, "site outside preview worker");
      let result;
      switch (packet.contract_version) {
        case "WordPressThemePreview@1": result = await preview(site, packet); break;
        case "WordPressThemePublicStyle@1":
          checkingPublicStyles = true;
          result = await publicStyles(site, packet);
          break;
        default: throw new Error("invalid contract");
      }
      const body = JSON.stringify(result);
      requireCondition(Buffer.byteLength(body) <= 16 << 20, "preview evidence exceeds its packet budget");
      response.end(body);
    } catch (error) {
      if (checkingPublicStyles) console.error("公开样式回读失败 %s", publicStyleFailure(error));
      response.writeHead(422).end();
    } finally {
      busy = false;
    }
  });
  server.listen(socket);
  for (const signal of ["SIGTERM", "SIGINT"]) {
    process.once(signal, () => server.close(() => process.exit(0)));
  }
}

start(loadConfig(configPath)).catch((error) => {
  console.error(error.message);
  process.exitCode = 1;
});
