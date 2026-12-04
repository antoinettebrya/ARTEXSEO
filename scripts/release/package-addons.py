#!/usr/bin/env python3
"""Package the deployable ARTEXSEO release components from this checkout."""

import argparse
import os
from pathlib import Path
import runpy
import subprocess
import tempfile
from zipfile import ZIP_DEFLATED, ZipFile


ROOT = Path(__file__).resolve().parents[2]
contract = runpy.run_path(str(Path(__file__).with_name("release-manifest.py")))


def archive(destination, files):
    with ZipFile(destination, "w", compression=ZIP_DEFLATED, compresslevel=9) as output:
        for source, name in files:
            output.write(source, name)


def under(source, destination):
    return [(item, f"{destination}/{item.relative_to(source).as_posix()}")
            for item in sorted(source.rglob("*")) if item.is_file()]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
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

    plugin = ROOT / "integrations" / "wordpress" / "artexseo-bridge"
    archive(out / f"artexseo-bridge-{version}.zip",
            under(plugin, "artexseo-bridge") + [(ROOT / "LICENSE", "artexseo-bridge/LICENSE")])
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
