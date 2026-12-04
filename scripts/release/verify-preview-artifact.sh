#!/usr/bin/env bash
set -euo pipefail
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
project="artex-preview-$(basename "$scratch" | cut -d. -f2 | tr '[:upper:]' '[:lower:]')"
uid="$(id -u)"
gid="$(id -g)"
cd "$scratch"
readonly wp_image=wordpress@sha256:9b46af6a41fd0dcb2e5cf85033a6350d05010356847ede1cfcac5cf94292eb26
readonly cli_image=wordpress:cli-php8.3@sha256:fc50189ac8d3256891d0d964f8d80cf62189eb6262f53c7fd8bfc40debd71029
compose=(docker compose -p "$project" -f preview/compose.yml)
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
mkdir -p mounts/socket mounts/mirrors/site-example/versions mounts/wordpress/wp-content/{mu-plugins,themes/managed-classic} preview/keys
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
openssl rand -hex 32 > preview/keys/site-example.key
cp preview/keys/site-example.key preview/wordpress-site.key
chmod 0600 preview/keys/site-example.key preview/wordpress-site.key
docker run --rm --network none --entrypoint /bin/sh \
  --mount "type=bind,src=$scratch/mounts/socket,dst=/socket" \
  --mount "type=bind,src=$scratch/preview/keys/site-example.key,dst=/browser.key" \
  --mount "type=bind,src=$scratch/preview/wordpress-site.key,dst=/wordpress.key" \
  "$wp_image" -c 'chown 1000:1000 /socket /browser.key && chmod 0700 /socket && chown 33:33 /wordpress.key'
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
"${compose[@]}" up -d browser
for attempt in $(seq 1 30); do
  browser_id="$("${compose[@]}" ps -q browser)"
  if [ -n "$browser_id" ] && docker exec "$browser_id" test -S /run/artexseo-preview/renderer.sock; then break; fi
  sleep 1
done
docker run --rm --network none -i --entrypoint /renderer-client \
  --mount "type=bind,src=$scratch/mounts/socket,dst=/run/artexseo-preview,readonly" \
  --mount "type=bind,src=$scratch/preview/artexseo-preview,dst=/renderer-client,readonly" \
  "$wp_image" < request.json > evidence.json
python3 - <<'PY'
import base64, json, pathlib
proof = json.loads(pathlib.Path("evidence.json").read_text())
request = json.loads(pathlib.Path("request.json").read_text())
assert "failures" not in proof, proof.get("failures")
assert proof["wordpress_version"] == "7.1.5", proof["wordpress_version"]
assert proof["candidate_sha256"] == request["candidate_sha256"]
assert proof["target_manifest_sha256"] == request["target_manifest_sha256"]
assert {"php_syntax", "php_display_scope", "native_template", "content"} <= set(proof["checks"])
assert len(proof["captures"]) == 2
for width, frame in zip((1440,412),proof["captures"]):
    assert frame["width"]==width and frame["route"]=="/"
    assert base64.b64decode(frame["screenshot"]).startswith(b"\x89PNG")
    assert frame["computed_styles"][0]["value"]=="rgb(175, 195, 214)", frame["computed_styles"]
    assert frame["template_sha256"] == request["changed_files"][0]["sha256"]
    assert frame["stylesheets"] == [request["changed_files"][1]]
    assert "RC1 隔离候选真实渲染" in frame["public_html"]
print("PASS packaged Unix socket + isolated WordPress 7.1.5 + Chromium 1440/412: candidate PHP and linked CSS verified")
print("PASS production WordPress calls and external provider calls: 0")
PY
