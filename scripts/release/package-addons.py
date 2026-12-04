#!/usr/bin/env python3
"""Package the deployable ARTEXSEO release components from this checkout."""

import argparse
import os
from pathlib import Path
import runpy
import subprocess
import tempfile
from zipfile import ZIP_DEFLATED, ZIP_STORED, ZipFile, ZipInfo


ROOT = Path(__file__).resolve().parents[2]


def archive(destination, files, *, stable=False):
    with ZipFile(destination, "w", compression=ZIP_DEFLATED, compresslevel=9) as output:
        for source, name in files:
            if stable:
                entry = ZipInfo(name)  # Fixed timestamp independent of checkout time.
                entry.create_system = 3
                entry.external_attr = 0o100644 << 16
                output.writestr(entry, source.read_bytes(), compress_type=ZIP_STORED)
            else:
                output.write(source, name)


def under(source, destination):
    return [(item, f"{destination}/{item.relative_to(source).as_posix()}")
            for item in sorted(source.rglob("*")) if item.is_file()]


def package_bridge(destination):
    plugin = ROOT / "integrations" / "wordpress" / "artexseo-bridge"
    if not (plugin / "artexseo-bridge.php").is_file():
        raise FileNotFoundError("WordPress Bridge plugin entry point is missing")
    destination.parent.mkdir(parents=True, exist_ok=True)
    archive(destination, under(plugin, "artexseo-bridge") + [(ROOT / "LICENSE", "artexseo-bridge/LICENSE")], stable=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version")
    parser.add_argument("--output", type=Path)
    parser.add_argument("--bridge-zip", type=Path, help="Build only the WordPress plugin ZIP at this path")
    args = parser.parse_args()
    if args.bridge_zip is not None:
        if args.version is not None or args.output is not None:
            parser.error("--bridge-zip cannot be combined with --version or --output")
        package_bridge(args.bridge_zip)
        return
    if args.version is None or args.output is None:
        parser.error("--version and --output are required to package all add-ons")
    contract = runpy.run_path(str(Path(__file__).with_name("release-manifest.py")))
    version = contract["release_version"](args.version)
    out = args.output.resolve()
    out.mkdir(parents=True, exist_ok=True)

    with tempfile.TemporaryDirectory(prefix="artexseo-release-") as temp:
        worker = Path(temp) / "artexseo-theme-worker"
        for architecture in ("amd64", "arm64"):
            subprocess.run(["go", "build", "-trimpath", "-ldflags", f"-s -w -buildid= -X main.version={version}",
                            "-o", str(worker), "./cmd/artexseo-theme-worker"],
                           cwd=ROOT, check=True, env={**os.environ, "CGO_ENABLED": "0",
                                                      "GOOS": "linux", "GOARCH": architecture})
            archive(out / f"artexseo-theme-worker-{version}-linux-{architecture}.zip",
                    [(worker, worker.name), (ROOT / "LICENSE", "LICENSE"),
                     (ROOT / "docs" / "RELEASE_INSTALL.md", "RELEASE_INSTALL.md")]
                    + under(ROOT / "deploy" / "worker", "deploy"))

    package_bridge(out / f"artexseo-bridge-{version}.zip")
    archive(out / f"artexseo-install-{version}.zip", [
        (ROOT / file, name) for file, name in (
            ("README.md", "README.md"), ("LICENSE", "LICENSE"), (".env.example", ".env.example"),
            ("docker-compose.ghcr.yml", "compose.yml"), ("docs/RELEASE_INSTALL.md", "RELEASE_INSTALL.md"),
            ("scripts/backup.sh", "scripts/backup.sh"),
            ("docs/architecture-freeze/RC1_SEO_FIELDS.md", "architecture-freeze/RC1_SEO_FIELDS.md"),
            ("docs/architecture-freeze/RC1_SINGLE_SITE_READINESS.md", "architecture-freeze/RC1_SINGLE_SITE_READINESS.md"),
            ("docs/architecture-freeze/R4_03_EXTERNAL_PILOT.md", "architecture-freeze/R4_03_EXTERNAL_PILOT.md"),
            ("integrations/wordpress/artexseo-theme-artifact-loader.php", "artexseo-theme-artifact-loader.php"),
            ("integrations/wordpress/theme-artifact-check.php", "preview/theme-artifact-check.php"),
            ("docs/architecture-freeze/R6_04C_3_REMOTE_THEME_OPERATIONS.md",
             "architecture-freeze/R6_04C_3_REMOTE_THEME_OPERATIONS.md"),
        )
    ] + under(ROOT / "deploy" / "preview", "preview")
      + under(ROOT / "integrations" / "wordpress" / "preview", "preview/wordpress")
      + under(ROOT / "deploy" / "worker", "worker")
      + [(schema, f"schemas/{schema.name}") for schema in
         sorted((ROOT / "integrations" / "wordpress").glob("wordpress-*.schema.json"))])


if __name__ == "__main__":
    main()
