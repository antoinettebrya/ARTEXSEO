#!/usr/bin/env bash
# Test helpers sourced by isolated.sh after WordPress and TLS are ready.

fixture_rest() {
  local method="$1" route="$2" expected="$3"
  local http_code
  local args=(--request "$method")
  if [ "$method" = POST ]; then
    args+=(--header 'Content-Type: application/json' --data '{}')
  fi
  http_code="$(curl --silent --show-error --max-time 8 --config "$fixture/rest-auth" \
    --cacert "$fixture/cert.pem" --noproxy '*' --resolve "$host:$port:127.0.0.1" \
    --output "$fixture/rest-response" --write-out '%{http_code}' \
    "${args[@]}" "https://$host:$port/wp-json/$route")" || return
  if [ "$http_code" != "$expected" ]; then
    printf 'Expected HTTP %s for %s %s, received %s\n' "$expected" "$method" "$route" "$http_code" >&2
    return 1
  fi
}

legacy_post_denied() {
  set_bridge_config "$1" || return
  fixture_rest POST artexseo/v1/executions 403 || return
  python3 - "$fixture/rest-response" <<'PY'
import json
import sys

with open(sys.argv[1]) as response:
    assert json.load(response)["code"] == "artexseo_legacy_write_disabled"
PY
}

legacy_identity() {
  fixture_rest GET artexseo/v1/identity 200 || return
  python3 - "$fixture/rest-response" "$ARTEX_WP_FIXTURE_ID" <<'PY'
import json
import sys

with open(sys.argv[1]) as response:
    identity = json.load(response)
assert identity["protocol"] == "artexseo-bridge/1"
assert identity["remote_site_identity"] == sys.argv[2]
assert identity["user_id"] == 2
assert identity["draft_create"] is False
assert identity["conditional_update"] is False
assert identity["media_alt"] is False
assert identity["description_field"] == ""
PY
}

legacy_receipt() {
  local execution="$1"
  fixture_rest GET "artexseo/v1/executions/$execution" 200 || return
  python3 - "$fixture/rest-response" "$execution" "$ARTEX_WP_FIXTURE_ID" "$ARTEX_WP_FIXTURE_DRAFT" <<'PY'
import json
import sys

with open(sys.argv[1]) as response:
    receipt = json.load(response)
assert receipt["execution_id"] == sys.argv[2]
assert receipt["remote_site_identity"] == sys.argv[3]
assert receipt["remote_object_type"] == "post"
assert receipt["remote_object_id"] == int(sys.argv[4])
assert receipt["approval_version"] == 2
assert "contract_version" not in receipt
PY
}

verify_legacy_rest() {
  (umask 077 && printf 'user = "fixture-pilot:%s"\n' "$(cat "$fixture/password")" > "$fixture/rest-auth")
  local valid="define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');"
  check V1_POST_missing_site legacy_post_denied ''
  check V1_POST_invalid_site legacy_post_denied "define('ARTEXSEO_BRIDGE_SITE_ID', 'Invalid Site');"
  check V1_POST_valid_site_no_flag legacy_post_denied "$valid"
  check V1_POST_valid_site_false_flag legacy_post_denied "$valid define('ARTEXSEO_BRIDGE_LEGACY_WRITES', false);"
  check V1_POST_valid_site_true_flag legacy_post_denied "$valid define('ARTEXSEO_BRIDGE_LEGACY_WRITES', true);"
  set_bridge_config "$valid"
  check V1_identity_read_only legacy_identity

  # Seed the historical receipt shape directly in the isolated WordPress
  # ledger. The current plugin serves it without requiring the legacy config.
  local execution
  execution="$(wp eval '
    global $wpdb;
    $post = get_posts(array("author" => 2, "post_status" => "draft", "numberposts" => 1))[0] ?? null;
    if (!$post) { throw new RuntimeException("Missing fixture draft"); }
    $id = wp_generate_uuid4();
    $receipt = array(
      "execution_id" => $id, "payload_hash" => hash("sha256", "legacy fixture"),
      "remote_site_identity" => get_option("artexseo_bridge_identity"),
      "approval_id" => wp_generate_uuid4(), "approval_version" => 2, "fencing_token" => 1,
      "remote_object_type" => "post", "remote_object_id" => (int) $post->ID,
      "remote_revision_id" => 0, "before_version" => "", "after_version" => hash("sha256", $post->post_title),
    );
    if ($wpdb->insert(artexseo_bridge_table(), array(
      "execution_id" => $id, "owner_id" => 2, "payload_hash" => $receipt["payload_hash"],
      "result" => wp_json_encode($receipt),
    )) !== 1) { throw new RuntimeException("Unable to seed historical receipt"); }
    echo $id;
  ')"
  set_bridge_config ''
  check V1_historical_receipt legacy_receipt "$execution"
  set_bridge_config "$valid"
  check V2_rejects_V1_receipt fixture_rest GET "artexseo/v2/executions/$execution" 404
}
