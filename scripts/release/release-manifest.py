#!/usr/bin/env python3
"""Generate RC1 artifact digests and the compatibility manifest."""

import argparse
from hashlib import sha256
import json
from pathlib import Path
import re
import zipfile


ROOT = Path(__file__).resolve().parents[2]
REPOSITORY = "antoinettebrya/ARTEXSEO"
IMAGE = "ghcr.io/antoinettebrya/artexseo"
VERSION = re.compile(r"v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?")


def release_version(value):
    match = VERSION.fullmatch(value)
    if not match or any(part.startswith("0") and len(part) > 1 and part.isascii() and part.isdecimal()
                        for part in (match[4] or "").split(".")):
        raise ValueError("release version must be a SemVer tag")
    return value.removeprefix("v")


def digest(path):
    with path.open("rb") as data:
        checksum = sha256()
        for block in iter(lambda: data.read(1024 * 1024), b""):
            checksum.update(block)
        return checksum.hexdigest()


def tree_digest(root, files):
    manifest = "".join(f"{digest(file)}  {file.relative_to(root).as_posix()}\n" for file in sorted(files))
    if not manifest:
        raise ValueError(f"missing files in {root}")
    return sha256(manifest.encode()).hexdigest()


def migration_set(directory):
    root = ROOT / "db" / directory
    ordered = sorted(root.glob("[0-9][0-9][0-9][0-9]_*.sql"))
    return {"highest": ordered[-1].name, "sha256": tree_digest(root, ordered)}


def archive_components(archives, bridge):
    components = {}
    for archive in archives:
        with zipfile.ZipFile(archive) as packaged:
            names = packaged.namelist()
            if archive.name == bridge:
                if "artexseo-bridge/artexseo-bridge.php" not in names:
                    raise ValueError("malformed Bridge archive")
                data = packaged.read("artexseo-bridge/artexseo-bridge.php").decode()
                plugin = re.search(r"^ \* Version: ([0-9.]+)$", data, flags=re.M)
                if not plugin:
                    raise ValueError("Bridge plugin lacks its version header")
                components["wordpress_bridge"] = {"artifact": archive.name, "version": plugin[1]}
            if re.search(r"^artexseo-install-", archive.name):
                loader = packaged.read("artexseo-theme-artifact-loader.php")
                components["wordpress_classic_loader"] = {"artifact": archive.name,
                    "path": "artexseo-theme-artifact-loader.php", "sha256": sha256(loader).hexdigest()}
                expected = ("preview/artexseo-preview", "preview/browser.cjs", "preview/compose.yml",
                            "preview/wordpress/artexseo-preview-loader.php")
                if not all(path in names for path in expected):
                    raise ValueError("isolated preview or readback entry absent from install archive")
                files = sorted(
                    (name for name in names if name.startswith("preview/") and not name.endswith("/")))
                components["preview"] = {"artifact": archive.name, "sha256": sha256("".join(
                    f"{sha256(packaged.read(name)).hexdigest()}  {name}\n" for name in files).encode()).hexdigest()}
    return components


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True)
    parser.add_argument("--revision", required=True)
    parser.add_argument("--image-digest", required=True)
    parser.add_argument("--preview-image-digest", required=True)
    parser.add_argument("--dist", type=Path, required=True)
    parser.add_argument("--web-dist", type=Path, required=True)
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args()
    if not re.fullmatch(r"[0-9a-f]{40}", args.revision):
        parser.error("revision must be a complete Git SHA")
    for image_digest in (args.image_digest, args.preview_image_digest):
        if not re.fullmatch(r"sha256:[0-9a-f]{64}", image_digest):
            parser.error("image outputs must supply both immutable manifest digests")
    version = release_version(args.version)
    bridge = f"artexseo-bridge-{version}.zip"
    expected = {bridge, f"artexseo-install-{version}.zip",
                *(f"artexseo-{version}-{platform}.zip" for platform in (
                    "linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64")),
                *(f"artexseo-theme-worker-{version}-linux-{architecture}.zip" for architecture in ("amd64", "arm64"))}
    archives = sorted(args.dist.glob("*.zip"))
    sbom = args.dist / f"artexseo-{version}.cdx.json"
    if {archive.name for archive in archives} != expected or not sbom.is_file():
        parser.error("release artifact set is incomplete or contains unexpected archives")
    skills = (ROOT / "scripts" / "release" / "skills.txt").read_text().splitlines()
    skill_files = [file for skill in skills for file in (ROOT / "skills" / skill).rglob("*") if file.is_file()]
    if len(skills) != 13 or len(set(skills)) != 13:
        parser.error("the registered professional Skills list must contain 13 distinct names")
    components = archive_components(archives, bridge)
    for value in components.values():
        value.setdefault("version", version)
    center_platforms = ("linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64")
    worker_platforms = ("linux/amd64", "linux/arm64")
    components.update({
        "center": {"version": version, "artifacts": {
            platform: f"artexseo-{version}-{platform.replace('/', '-')}.zip" for platform in center_platforms}},
        "embedded_ui": {"version": version, "zip_build_sha256": tree_digest(args.web_dist,
            [file for file in args.web_dist.rglob("*") if file.is_file()])},
        "theme_worker": {"version": version, "artifacts": {
            platform: f"artexseo-theme-worker-{version}-{platform.replace('/', '-')}.zip" for platform in worker_platforms}},
        "skills": {"version": version, "names": skills, "sha256": tree_digest(ROOT / "skills", skill_files)},
    })
    schemas = sorted((ROOT / "integrations" / "wordpress").glob("wordpress-*.schema.json"))
    manifest = {
        "format": "ARTEXSEOReleaseManifest@1",
        "designation": {"1.0.0-rc.1": "R6-RC1", "1.0.0-rc.2": "R6-RC1.1"}.get(version),
        "version": version, "tag": f"v{version}", "git_sha": args.revision,
        "repository": REPOSITORY, "published": not args.dry_run,
        "images": {"center": f"{IMAGE}@{args.image_digest}", "preview": f"{IMAGE}-preview@{args.preview_image_digest}"},
        "components": components,
        "artifacts": {file.name: {"sha256": digest(file), "bytes": file.stat().st_size} for file in [*archives, sbom]},
        "migrations": {"platform": migration_set("migrations"), "seo": migration_set("seo_migrations")},
        "compatibility": {
            "postgresql": "16",
            "isolated_preview": {"wordpress": "7.1.5", "php": "8.3", "engine": "Chromium",
                "adapter": "classic_theme", "deployment": "dedicated isolated WordPress snapshot"},
            "bridge": {"legacy_read": ["V1", "V2"], "write_endpoints": ["V2 approved", "V3 scoped"],
                "schemas": {schema.name: digest(schema) for schema in schemas},
                "seo_metadata": {"adapter": "bridge_native", "contract": "WordPressPublish@4",
                    "fields": ["seo_title", "meta_description"], "scope": ["post", "page"],
                    "requires": "explicit Bridge opt-in, supported native title output, and a matching approved site policy",
                    "unsupported": "SEO plugins that own document title or description"},
                "preview_routes_per_batch": 12, "impact_routes_max": 512, "contracts": ["WordPressThemeRemoteControl@1", "WordPressThemePreview@1",
                    "WordPressThemePublicStyle@1", "WordPressTemplateBatchEvidence@1", "WordPressTemplateBatchEvidence@2"]},
            "production_qualification": "WRT-30 follows separate site pilot approval",
            "upgrade_rollback": "Stop center, back up PostgreSQL plus data/keys/mirrors, restore them together with matching versions",
        },
        "support": f"https://github.com/{REPOSITORY}/issues",
    }
    if version == "1.0.0-rc.2":
        manifest["compatibility"]["deployment_qualification"] = {
            "previous_candidate": {"version": "1.0.0-rc.1", "git_sha": "5ec44791f611d5687188bc266bf8657e8255f797"},
            "classic": "verified generations readable by a separate PHP UID under the worker's umask 0077",
            "preview": "candidate preview and public style readback after abnormal renderer restart",
            "legacy_post_metadata": "archived plain-body and SEO evidence, a new task and independent QA before update",
        }
    output = args.dist / "release-manifest.json"
    output.write_text(json.dumps(manifest, ensure_ascii=False, indent=2, sort_keys=True) + "\n")
    (args.dist / "SHA256SUMS").write_text("".join(f"{digest(file)}  {file.name}\n" for file in [*archives, sbom, output]))


if __name__ == "__main__":
    main()
