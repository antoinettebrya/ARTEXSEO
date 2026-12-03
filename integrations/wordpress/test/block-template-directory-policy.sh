# shellcheck shell=bash
check_block_template_directory_policy() {
  local remote=/var/www/html/wp-content/artex-block-template-directory-policy.php
  local legacy broad reordered narrow foreign invalid disabled malformed
  docker cp integrations/wordpress/test/block-template-directory-policy.php "$prefix-wp:$remote" || return
  set_bridge_config "define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');
define('ARTEXSEO_PILOT_USER_ID', $release_user);
define('ARTEXSEO_BRIDGE_TEMPLATE_DISCOVERY_ENABLED', true);" || return
  legacy="$(wp eval-file "$remote" legacy "$release_user")" || return
  broad="$(wp eval-file "$remote" directory "$release_user")" || return
  reordered="$(wp eval-file "$remote" reordered "$release_user")" || return
  narrow="$(wp eval-file "$remote" parts "$release_user")" || return
  foreign="$(wp eval-file "$remote" wrong_theme "$release_user")" || return
  invalid="$(wp eval-file "$remote" invalid "$release_user")" || return
  disabled="$(wp eval-file "$remote" disabled "$release_user")" || return
  malformed="$(wp eval-file "$remote" malformed_targets "$release_user")" || return
  [[ "$broad" =~ ^[a-f0-9]{64}$ && "$legacy" == "$foreign" && "$legacy" == "$invalid" && "$broad" == "$reordered" &&
     "$broad" != "$legacy" && "$broad" != "$narrow" && "$disabled" == disabled && "$malformed" == disabled ]]
}

check Block_directory_policy_permission_and_fingerprint check_block_template_directory_policy
