#!/bin/sh
set -eu

[ "$#" -eq 1 ] || { printf '%s\n' '用法：copy-skills.sh <目标目录>' >&2; exit 2; }
source_root=$(CDPATH='' cd -- "$(dirname -- "$0")/../.." && pwd)
destination=$1
mkdir -p "$destination"
while IFS= read -r skill; do
    case "$skill" in ''|*[!a-z-]*) exit 1 ;; esac
    test -f "$source_root/skills/$skill/SKILL.md"
    cp -R "$source_root/skills/$skill" "$destination/"
done < "$source_root/scripts/release/skills.txt"
