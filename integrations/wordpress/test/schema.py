"""Validate the installed V1 contract and the V2 payload produced in Go."""
import argparse
import json
from pathlib import Path

from jsonschema import Draft202012Validator

root = Path(__file__).resolve().parents[1]
parser = argparse.ArgumentParser()
parser.add_argument("--schema", choices=("v1", "v2"))
parser.add_argument("payload", nargs="?")
args = parser.parse_args()

names = {"v1": "wordpress-write.schema.json", "v2": "wordpress-write-v2.schema.json"}
selected = (names[args.schema],) if args.schema else names.values()
for name in selected:
    schema = json.loads((root / name).read_text())
    Draft202012Validator.check_schema(schema)
    print(f"{name}: valid Draft 2020-12 schema")

if args.payload:
    command = json.loads(Path(args.payload).read_text())
    validator = Draft202012Validator(schema)
    validator.validate(command)
    action = command["actions"][0]
    action["action_type"] = "publish"
    assert not validator.is_valid(command)
    print("Go-generated V2 request accepted and publish field rejected")
