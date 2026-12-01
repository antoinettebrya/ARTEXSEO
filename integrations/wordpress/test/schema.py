"""Validate the installed V1 contract and the V2 payload produced in Go."""
import json
import sys
from pathlib import Path

from jsonschema import Draft202012Validator

root = Path(__file__).resolve().parents[1]
for name in ("wordpress-write.schema.json", "wordpress-write-v2.schema.json"):
    schema = json.loads((root / name).read_text())
    Draft202012Validator.check_schema(schema)
    print(f"{name}: valid Draft 2020-12 schema")

if len(sys.argv) > 1:
    command = json.loads(Path(sys.argv[1]).read_text())
    validator = Draft202012Validator(schema)
    validator.validate(command)
    action = command["actions"][0]
    action["action_type"] = "publish"
    assert not validator.is_valid(command)
    print("Go-generated V2 request accepted and publish field rejected")
