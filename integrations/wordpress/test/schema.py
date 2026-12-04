"""Validate Bridge schemas and protocol payloads produced by Go fixtures."""
import argparse
import json
from pathlib import Path

from jsonschema import Draft202012Validator

root = Path(__file__).resolve().parents[1]
parser = argparse.ArgumentParser()
parser.add_argument("--schema", choices=("v1", "v2", "v3", "media", "v3-media", "v3-managed", "v4-seo"))
parser.add_argument("payload", nargs="?")
args = parser.parse_args()

names = {"v1": "wordpress-write.schema.json", "v2": "wordpress-write-v2.schema.json",
         "v3": "wordpress-publish.schema.json", "media": "wordpress-media.schema.json",
         "v3-media": "wordpress-publish-v2.schema.json", "v3-managed": "wordpress-publish-v3.schema.json",
         "v4-seo": "wordpress-publish-v4.schema.json"}
selected = (names[args.schema],) if args.schema else names.values()
for name in selected:
    schema = json.loads((root / name).read_text())
    Draft202012Validator.check_schema(schema)
    print(f"{name}: valid Draft 2020-12 schema")

if args.payload:
    command = json.loads(Path(args.payload).read_text())
    validator = Draft202012Validator(schema)
    validator.validate(command)
    if args.schema == "v2":
        command["actions"][0]["action_type"] = "publish"
        assert not validator.is_valid(command)
        print("Go-generated V2 request accepted and publish field rejected")
    elif args.schema in ("v3", "v3-media", "v3-managed", "v4-seo"):
        if args.schema == "v3-managed":
            admission = command["grant"].pop("page_update_admission_id")
            assert not validator.is_valid(command)
            command["grant"]["page_update_admission_id"] = admission
        command["grant"]["revoked_at"] = "2026-12-02T00:00:00Z"
        assert not validator.is_valid(command)
        print("Generated release request accepted and revoked grant rejected")
    elif args.schema == "media":
        command["width"] = 4097
        assert not validator.is_valid(command)
        print("Go-generated media request accepted and oversized dimensions rejected")
