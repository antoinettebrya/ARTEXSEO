#!/usr/bin/env bash
set -Eeuo pipefail
trap 'printf "Preview artifact verification failed at line %s\n" "$LINENO" >&2' ERR
umask 022
if [ "$#" -ne 2 ]; then
  printf '%s\n' "用法：$0 <本机安装 ZIP> <已导入的预览镜像>" >&2
  exit 2
fi
case "$1" in /*) archive="$1" ;; *) archive="$PWD/$1" ;; esac
test -f "$archive"
image="$2"
docker image inspect "$image" >/dev/null
scratch="$(mktemp -d "${TMPDIR:-/tmp}/artexseo-preview-artifact.XXXXXXXX")"
scratch="$(cd "$scratch" && pwd -P)"
project="artex-preview-$(basename "$scratch" | cut -d. -f2 | tr '[:upper:]' '[:lower:]')"
uid="$(id -u)"
gid="$(id -g)"
cd "$scratch"
readonly wp_image=wordpress@sha256:9b46af6a41fd0dcb2e5cf85033a6350d05010356847ede1cfcac5cf94292eb26
readonly cli_image=wordpress:cli-php8.3@sha256:fc50189ac8d3256891d0d964f8d80cf62189eb6262f53c7fd8bfc40debd71029
compose=(docker compose -p "$project" -f preview/compose.yml -f preview/browser-fixture.yml)
cleanup() {
  if [ "$?" -ne 0 ]; then "${compose[@]}" logs --tail=25 browser wordpress >&2 || true; fi
  "${compose[@]}" down --volumes >/dev/null 2>&1 || true
  cd /
  if ! rm -rf "$scratch" 2>/dev/null; then
    docker run --rm --network none --entrypoint /bin/sh \
      --mount "type=bind,src=$scratch,dst=/fixture" "$wp_image" \
      -c 'chown -R "$1:$2" /fixture && chmod -R u+rwX /fixture' sh "$uid" "$gid"
    rm -rf "$scratch"
  fi
}
trap cleanup EXIT
unzip -q "$archive"
mkdir -p mounts/socket mounts/mirrors/site-example/versions mounts/wordpress/wp-content/{mu-plugins,themes/managed-classic} \
  mounts/browser-home/.pki/nssdb mounts/browser-home/.local/share/pki/nssdb mounts/socket-tests/{regular,live,foreign} preview/keys
chmod 0755 mounts
export ARTEXSEO_PREVIEW_IMAGE="$image"
export ARTEXSEO_PREVIEW_SOCKET_DIR="$scratch/mounts/socket"
export ARTEXSEO_PREVIEW_MIRRORS="$scratch/mounts/mirrors"
export ARTEXSEO_PREVIEW_WORDPRESS="$scratch/mounts/wordpress"
ARTEXSEO_PREVIEW_DB_PASSWORD="$(openssl rand -hex 16)"
export ARTEXSEO_PREVIEW_DB_PASSWORD
cp preview/browser.example.json preview/browser.json
cp preview/wordpress-config.example.php preview/wordpress-config.php
cp preview/wordpress/artexseo-preview-loader.php mounts/wordpress/wp-content/mu-plugins/
cat > preview/browser-fixture.yml <<'YAML'
services:
  browser:
    environment:
      HOME: /var/lib/artexseo-fixture-browser
      XDG_DATA_HOME: /var/lib/artexseo-fixture-browser/.local/share
    volumes:
      - ../mounts/browser-home:/var/lib/artexseo-fixture-browser
YAML

# Test the real HTTPS readback contract with an ephemeral root trusted only by the fixture browser.
(
  umask 077
  mkdir tls
  openssl req -new -x509 -newkey rsa:2048 -nodes -days 1 -sha256 \
    -subj '/CN=ARTEXSEO Fixture Root' -addext 'basicConstraints=critical,CA:TRUE' \
    -addext 'keyUsage=critical,keyCertSign,cRLSign' \
    -keyout tls/root.key -out tls/root.pem 2> tls/openssl.log
  openssl req -new -newkey rsa:2048 -nodes -subj '/CN=site-example.public.internal' \
    -keyout tls/site.key -out tls/site.csr 2>> tls/openssl.log
  cat > tls/site.ext <<'CONF'
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectAltName=DNS:site-example.public.internal
CONF
  openssl x509 -req -days 1 -sha256 -extfile tls/site.ext -in tls/site.csr \
    -CA tls/root.pem -CAkey tls/root.key -CAcreateserial -out tls/site.pem 2>> tls/openssl.log
)
cat > tls/site.conf <<'CONF'
<VirtualHost *:443>
  ServerName site-example.public.internal
  DocumentRoot /var/www/html
  SSLEngine on
  SSLCertificateFile /etc/apache2/artexseo-fixture.pem
  SSLCertificateKeyFile /etc/apache2/artexseo-fixture.key
</VirtualHost>
CONF
python3 - <<'PY'
import json, pathlib
browser = pathlib.Path("preview/browser.json")
config = json.loads(browser.read_text())
config[0]["live_origin"] = "https://site-example.public.internal"
config[0]["live_address"] = config[0]["preview_address"]
browser.write_text(json.dumps(config))
wordpress = pathlib.Path("preview/wordpress-config.php")
config = wordpress.read_text()
config = config.replace(
    "define('WP_HOME', 'http://site-example.preview.internal');\ndefine('WP_SITEURL', 'http://site-example.preview.internal');",
    """$fixture_origin = isset($_SERVER['HTTPS'], $_SERVER['HTTP_HOST']) &&
    $_SERVER['HTTPS'] === 'on' && $_SERVER['HTTP_HOST'] === 'site-example.public.internal'
    ? 'https://site-example.public.internal' : 'http://site-example.preview.internal';
define('WP_HOME', $fixture_origin);
define('WP_SITEURL', $fixture_origin);""",
)
assert "define('WP_HOME', $fixture_origin)" in config
wordpress.write_text(config)
PY
openssl rand -hex 32 > preview/keys/site-example.key
cp preview/keys/site-example.key preview/wordpress-site.key
chmod 0600 preview/keys/site-example.key preview/wordpress-site.key
docker run --rm --network none --entrypoint /bin/sh \
  --mount "type=bind,src=$scratch/mounts/socket,dst=/socket" \
  --mount "type=bind,src=$scratch/mounts/browser-home,dst=/browser-home" \
  --mount "type=bind,src=$scratch/mounts/socket-tests,dst=/socket-tests" \
  --mount "type=bind,src=$scratch/preview/keys/site-example.key,dst=/browser.key" \
  --mount "type=bind,src=$scratch/preview/wordpress-site.key,dst=/wordpress.key" \
  "$wp_image" -c 'chown 1000:1000 /socket /browser.key && chmod 0700 /socket && chown 33:33 /wordpress.key &&
    chown -R 1000:1000 /browser-home && chown 1000:1000 /socket-tests/* && chmod 0700 /socket-tests/*'

# Seed the disposable trust store with the renderer image's NSS version, UID and absolute path.
# The temporary setup container leaves the published image and system trust unchanged.
docker run --rm --user 0:0 --entrypoint /bin/sh \
  --env HOME=/var/lib/artexseo-fixture-browser --env XDG_DATA_HOME=/var/lib/artexseo-fixture-browser/.local/share \
  --mount "type=bind,src=$scratch/mounts/browser-home,dst=/var/lib/artexseo-fixture-browser" \
  --mount "type=bind,src=$scratch/tls/root.pem,dst=/fixture-root.pem,readonly" \
  "$image" -ec '
    nss_version="$(dpkg-query -W libnss3 | cut -f2)"
    if ! command -v certutil >/dev/null; then
      sed -i "s|http://deb.debian.org|https://deb.debian.org|g" /etc/apt/sources.list.d/debian.sources
      apt-get -o Acquire::Retries=2 -o Acquire::https::Timeout=30 -q update
      DEBIAN_FRONTEND=noninteractive apt-get -o Acquire::Retries=2 -o Acquire::https::Timeout=30 -qy \
        install --no-install-recommends "libnss3-tools=$nss_version"
    fi
    test "$(dpkg-query -W libnss3-tools | cut -f2)" = "$nss_version"
    cp /fixture-root.pem /tmp/artexseo-ca.pem
    chmod 0644 /tmp/artexseo-ca.pem
    as_browser() { setpriv --reuid=1000 --regid=1000 --clear-groups certutil "$@"; }
    expected="$(tr -d "\r\n" < /fixture-root.pem)"
    for store in "$HOME/.pki/nssdb" "$XDG_DATA_HOME/pki/nssdb"; do
      as_browser -N -d "sql:$store" --empty-password
      as_browser -A -d "sql:$store" -t "C,," -n "ARTEXSEO fixture root" -i /tmp/artexseo-ca.pem
      actual="$(as_browser -L -d "sql:$store" -n "ARTEXSEO fixture root" -a | tr -d "\r\n")"
      test "$actual" = "$expected"
      as_browser -L -d "sql:$store" | grep -Eq "^ARTEXSEO fixture root +C,,[[:space:]]*$"
    done
    printf "PASS fixture CA readback at both renderer paths with NSS %s and UID 1000\n" "$nss_version"
  '
theme="$scratch/mounts/wordpress/wp-content/themes/managed-classic"
cat > "$theme/style.css" <<'CSS'
/* Theme Name: Managed Classic */
body { background-color: #d9ebef; }
CSS
cat > "$theme/index.php" <<'PHP'
<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>RC1</title>
<link rel="stylesheet" href="<?php echo esc_url(get_stylesheet_uri()); ?>"><?php wp_head(); ?>
</head><body><main><h1>ARTEXSEO 隔离预览</h1><p>真实 WordPress 候选渲染</p></main><?php wp_footer(); ?></body></html>
PHP
export artexseo_theme="$theme" artexseo_scratch="$scratch"
python3 - <<'PY'
from pathlib import Path
import hashlib, json, os
root=Path(os.environ["artexseo_scratch"])
theme=Path(os.environ["artexseo_theme"])
source = {name: (theme / name).read_bytes() for name in ("index.php", "style.css")}
candidate = {"index.php": source["index.php"].replace("真实 WordPress 候选渲染".encode(), "RC1 隔离候选真实渲染".encode()),
             "style.css": source["style.css"].replace(b"#d9ebef", b"#afc3d6")}
digest = lambda data: hashlib.sha256(data).hexdigest()
files = lambda document: [{"path": name, "sha256": digest(document[name])} for name in sorted(document)]
manifest = lambda document: digest(json.dumps(files(document), separators=(",", ":")).encode())
target = manifest(candidate)
generation = (root / "mounts/mirrors/site-example/versions") / target
generation.mkdir()
for name, body in candidate.items():
    (generation / name).write_bytes(body)
request = dict(contract_version="WordPressThemePreview@1", site_id="site-example", stylesheet="managed-classic",
               task_id="00000000-0000-4000-8000-000000000001", source_manifest_sha256=manifest(source),
               target_manifest_sha256=target, candidate_sha256=digest(b"preview-artifact-fixture"),
               candidate_directory=f"/var/lib/artexseo-preview/mirrors/site-example/versions/{target}",
               routes=["/"], changed_files=files(candidate),
               style_probes=[{"selector":"body","property":"background-color"}])
(root/"request.json").write_text(json.dumps(request))
probes = [{"selector": "body", "property": "background-color"}]
public = dict(contract_version="WordPressThemePublicStyle@1", site_id="site-example",
              origin="https://site-example.public.internal", route="/",
              frames=[dict(width=width, computed_styles=probes) for width in (1440, 412)])
(root/"public-request.json").write_text(json.dumps(public))
PY
"${compose[@]}" up -d snapshot_db wordpress
wp_id="$("${compose[@]}" ps -q wordpress)"
database_id="$("${compose[@]}" ps -q snapshot_db)"
wp() {
  docker run --rm --network "${project}_snapshot" --volumes-from "$wp_id" --user 33:33 \
     -e WORDPRESS_DB_HOST=snapshot_db -e WORDPRESS_DB_USER=wp_preview -e WORDPRESS_DB_NAME=wp_preview \
     -e WORDPRESS_DB_PASSWORD="$ARTEXSEO_PREVIEW_DB_PASSWORD" "$cli_image" wp "$@"
}
for attempt in $(seq 1 90); do
  if docker exec "$wp_id" test -s /var/www/html/wp-config.php &&
    docker exec "$database_id" healthcheck.sh --connect --innodb_initialized; then break; fi
  sleep 1
done
docker exec "$wp_id" test -s /var/www/html/wp-config.php
docker exec "$database_id" healthcheck.sh --connect --innodb_initialized
wp core install --url=http://site-example.preview.internal --title=ARTEXSEO-RC1 \
  --admin_user=isolated-owner --admin_password="$(openssl rand -hex 18)" --admin_email=fixture@example.invalid --skip-email >/dev/null
wp rewrite structure '/%postname%/' >/dev/null
wp theme activate managed-classic
docker cp tls/site.pem "$wp_id:/etc/apache2/artexseo-fixture.pem"
docker cp tls/site.key "$wp_id:/etc/apache2/artexseo-fixture.key"
docker cp tls/site.conf "$wp_id:/etc/apache2/sites-available/artexseo-fixture.conf"
docker exec "$wp_id" sh -ec 'a2enmod ssl && a2ensite artexseo-fixture && apache2ctl graceful' >/dev/null

socket_path=/run/artexseo-preview/renderer.sock
socket_mount="type=bind,src=$scratch/mounts/socket,dst=/run/artexseo-preview"
wait_for_socket() {
  local container="$1" attempt
  for attempt in $(seq 1 30); do
    if docker exec "$container" node -e '
      const client = require("node:net").createConnection(process.argv[1]);
      client.once("connect", () => { client.destroy(); process.exit(0); });
      client.once("error", () => process.exit(1));
      client.setTimeout(1000, () => process.exit(1));
    ' "$socket_path" >/dev/null 2>&1; then return; fi
    sleep 1
  done
  return 1
}

socket_stamp() {
  docker run --rm --network none --entrypoint /usr/bin/stat --mount "$socket_mount,readonly" \
    "$wp_image" -c '%d:%i:%u:%a:%F' "$socket_path"
}

render() {
  docker run --rm --network none -i --entrypoint /renderer-client \
    --mount "$socket_mount,readonly" \
    --mount "type=bind,src=$scratch/preview/artexseo-preview,dst=/renderer-client,readonly" \
    "$wp_image" < "$1" > "$2"
}

check_candidate() {
  render request.json evidence.json
  python3 - "$1" <<'PY'
import base64, json, pathlib, sys
proof = json.loads(pathlib.Path("evidence.json").read_text())
request = json.loads(pathlib.Path("request.json").read_text())
assert "failures" not in proof, proof.get("failures")
assert proof["wordpress_version"] == "7.1.5", proof["wordpress_version"]
assert proof["candidate_sha256"] == request["candidate_sha256"]
assert proof["target_manifest_sha256"] == request["target_manifest_sha256"]
assert {"php_syntax", "php_display_scope", "native_template", "content"} <= set(proof["checks"])
assert len(proof["captures"]) == 2
for width, frame in zip((1440, 412), proof["captures"]):
    assert frame["width"] == width and frame["route"] == "/"
    assert base64.b64decode(frame["screenshot"]).startswith(b"\x89PNG")
    assert frame["computed_styles"][0]["value"] == "rgb(175, 195, 214)", frame["computed_styles"]
    assert frame["template_sha256"] == request["changed_files"][0]["sha256"]
    assert frame["stylesheets"] == [request["changed_files"][1]]
    assert "RC1 隔离候选真实渲染" in frame["public_html"]
print(f"PASS {sys.argv[1]}: packaged Unix socket, WordPress 7.1.5 and Chromium 1440/412 verified candidate PHP and CSS")
PY
}

diagnose_chromium_https() {
  docker exec "$browser_id" sh -c 'for name in pids.current pids.max pids.events; do
    if [ -r "/sys/fs/cgroup/$name" ]; then
      printf "%s: " "$name"
      cat "/sys/fs/cgroup/$name"
    fi
  done' >&2
  docker exec -i "$browser_id" node >&2 <<'JS'
const { chromium } = require("playwright");
const target = "https://site-example.public.internal/wp-content/themes/managed-classic/style.css";
(async () => {
  const browser = await chromium.launch({ headless: true, chromiumSandbox: false, timeout: 10000,
    args: ["--disable-background-networking", "--proxy-server=direct://",
      "--host-resolver-rules=MAP site-example.public.internal 172.30.64.10,MAP * ~NOTFOUND"] });
  try {
    const context = await browser.newContext({ javaScriptEnabled: false, serviceWorkers: "block", acceptDownloads: false });
    const page = await context.newPage();
    await page.route("**/*", (route) => route.request().url() === target ? route.continue() : route.abort());
    const response = await page.goto(target, { waitUntil: "load", timeout: 10000 });
    if (!response?.ok() || response.url() !== target) throw new Error("unexpected fixture response");
    console.error("Chromium HTTPS diagnostic verified the fixture");
  } finally {
    await browser.close();
  }
})().catch((error) => {
  const network = error.message.match(/\bnet::(ERR_[A-Z0-9_]{1,48})\b/u);
  const stage = error.message.startsWith("browserType.launch:") ? "chromium_launch_failed" : "unexpected_fixture_response";
  console.error("Chromium HTTPS diagnostic failed: %s", network?.[1] || stage);
  process.exitCode = 1;
});
JS
}

check_public_styles() {
  if ! render public-request.json public-evidence.json; then
    diagnose_chromium_https || true
    return 1
  fi
  python3 - "$1" "$2" <<'PY'
import json, pathlib, sys
proof = json.loads(pathlib.Path("public-evidence.json").read_text())
expected = json.loads(pathlib.Path("public-request.json").read_text())
assert {key: value for key, value in proof.items() if key != "frames"} == {
    key: value for key, value in expected.items() if key != "frames"
}, proof
assert [frame["width"] for frame in proof["frames"]] == [1440, 412]
for frame in proof["frames"]:
    assert frame["computed_styles"] == [
        {"selector": "body", "property": "background-color", "value": sys.argv[2]}
    ], frame
print(f"PASS {sys.argv[1]}: isolated public HTTPS readback verified actual Chromium styles at 1440/412")
PY
}

require_refusal() {
  local expected_status="$1" diagnostic="${2:-}" status=0
  "${compose[@]}" run --rm --no-deps -T browser > refused.log 2>&1 || status=$?
  if [ "$status" -ne "$expected_status" ]; then
    cat refused.log >&2
    printf 'Unexpected second listener exit: %s\n' "$status" >&2
    return 1
  fi
  if [ -n "$diagnostic" ] && ! grep -Fq "$diagnostic" refused.log; then
    cat refused.log >&2
    return 1
  fi
}

use_socket_fixture() {
  export ARTEXSEO_PREVIEW_SOCKET_DIR="$scratch/mounts/socket-tests/$1"
  socket_mount="type=bind,src=$ARTEXSEO_PREVIEW_SOCKET_DIR,dst=/run/artexseo-preview"
}

"${compose[@]}" up -d browser
browser_id="$("${compose[@]}" ps -q browser)"
wait_for_socket "$browser_id"
docker exec -i "$browser_id" sh -c 'umask 077; cat > /tmp/artexseo-fixture-ca.pem' < tls/root.pem
docker exec "$browser_id" curl --silent --show-error --fail --noproxy '*' \
  --retry 4 --retry-connrefused --retry-delay 1 --max-time 10 \
  --cacert /tmp/artexseo-fixture-ca.pem --resolve site-example.public.internal:443:172.30.64.10 \
  https://site-example.public.internal/wp-content/themes/managed-classic/style.css > tls/https.css
cmp "$theme/style.css" tls/https.css
printf '%s\n' 'PASS renderer network verified fixture HTTPS certificate, hostname and CSS with curl'
check_candidate "before crash"
check_public_styles "before crash" "rgb(217, 235, 239)"
original_socket="$(socket_stamp)"
require_refusal 73
test "$(socket_stamp)" = "$original_socket"
printf '%s\n' 'PASS concurrent container could not replace the active socket'

# A manual Docker kill pauses the restart policy, so the fixture can inspect the actual stale socket.
docker update --restart=no "$browser_id" >/dev/null
docker kill --signal KILL "$browser_id" >/dev/null
test "$(docker inspect -f '{{.State.ExitCode}}' "$browser_id")" = 137
test "$(socket_stamp)" = "$original_socket"
docker update --restart=unless-stopped "$browser_id" >/dev/null
docker start "$browser_id" >/dev/null
wait_for_socket "$browser_id"
printf '%s\n' 'PASS service restarted with the stale socket left in place'

# Kill Node rather than the init process to exercise the deployed restart policy too.
restart_count="$(docker inspect -f '{{.RestartCount}}' "$browser_id")"
docker exec "$browser_id" node -e '
  const fs = require("node:fs");
  const children = fs.readFileSync("/proc/1/task/1/children", "utf8").trim().split(/\s+/);
  for (const pid of children) {
    if (fs.readFileSync("/proc/" + pid + "/cmdline", "utf8").split("\0").includes("/opt/artexseo-preview/browser.cjs")) {
      process.kill(Number(pid), "SIGKILL");
      process.exit(0);
    }
  }
  process.exit(1);
'
for attempt in $(seq 1 30); do
  if [ "$(docker inspect -f '{{.RestartCount}}' "$browser_id")" -gt "$restart_count" ]; then break; fi
  sleep 1
done
test "$(docker inspect -f '{{.RestartCount}}' "$browser_id")" -gt "$restart_count"
wait_for_socket "$browser_id"
check_candidate "after automatic restart"
python3 - <<'PY'
import pathlib
css = pathlib.Path("mounts/wordpress/wp-content/themes/managed-classic/style.css")
css.write_text(css.read_text().replace("#d9ebef", "#8cc7d8"))
PY
check_public_styles "after automatic restart" "rgb(140, 199, 216)"

"${compose[@]}" stop browser >/dev/null
use_socket_fixture regular
docker run --rm --network none --user 1000:1000 --entrypoint /bin/sh --mount "$socket_mount" "$wp_image" \
  -c 'umask 077; printf fixture > "$1"' sh "$socket_path"
require_refusal 1 '预览套接字所有者、权限或文件类型无效'
docker run --rm --network none --user 1000:1000 --entrypoint /bin/sh --mount "$socket_mount" "$wp_image" \
  -c 'test -f "$1" && test ! -L "$1" && test "$(cat "$1")" = fixture && rm "$1"' sh "$socket_path"
printf '%s\n' 'PASS regular file at socket path remained intact'

use_socket_fixture live
"${compose[@]}" run --rm --no-deps -T --entrypoint node browser -e '
  const assert = require("node:assert/strict");
  const fs = require("node:fs");
  const net = require("node:net");
  const { execFile } = require("node:child_process");
  const socket = process.argv[1];
  process.umask(0o077);
  const legacy = net.createServer((client) => client.end());
  legacy.listen(socket, () => {
    const original = fs.lstatSync(socket);
    execFile(process.execPath, ["/opt/artexseo-preview/browser.cjs"], { timeout: 5000 },
      (error, _stdout, stderr) => {
        assert.equal(error?.code, 1, stderr);
        assert.match(stderr, /预览套接字仍在使用或无法确认状态/);
        assert.equal(fs.lstatSync(socket).ino, original.ino);
        const client = net.createConnection(socket);
        client.once("connect", () => { client.destroy(); legacy.close(); });
        client.setTimeout(1000, () => process.exit(1));
      });
  });
' "$socket_path"
printf '%s\n' 'PASS uncoordinated live listener remained intact'

# Keep both test UIDs on a Linux filesystem so host bind mounts cannot remap the socket owner.
docker run --rm --network none --user 0:0 --entrypoint node \
  --tmpfs /run/artexseo-preview:rw,uid=1000,gid=1000,mode=0700 \
  --mount "type=bind,src=$scratch/preview/browser.json,dst=/etc/artexseo-preview/browser.json,readonly" \
  --mount "type=bind,src=$scratch/preview/keys,dst=/etc/artexseo-preview/keys,readonly" "$image" -e '
  const assert = require("node:assert/strict");
  const { execFileSync, spawnSync } = require("node:child_process");
  const fs = require("node:fs");
  const socket = process.argv[1];
  execFileSync(process.execPath, ["-e", "process.umask(0o077); " +
    "require(\"node:net\").createServer().listen(process.argv[1], () => process.exit(0));", socket], { timeout: 3000 });
  const foreign = fs.lstatSync(socket);
  assert(foreign.isSocket() && foreign.uid === 0 && (foreign.mode & 0o777) === 0o700);
  const rejected = spawnSync(process.execPath, ["/opt/artexseo-preview/browser.cjs"],
    { uid: 1000, gid: 1000, encoding: "utf8", timeout: 5000 });
  assert.equal(rejected.status, 1, rejected.stderr);
  assert.match(rejected.stderr, /预览套接字所有者、权限或文件类型无效/);
  const retained = fs.lstatSync(socket);
  assert(retained.isSocket() && retained.uid === foreign.uid && retained.ino === foreign.ino);
' "$socket_path"
printf '%s\n' 'PASS socket owned by a different user remained intact'
printf '%s\n' 'PASS production WordPress calls and external provider calls: 0'
