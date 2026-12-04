<?php
// Include only on the disposable WordPress snapshot.
define('WP_ENVIRONMENT_TYPE', 'local');
define('WP_HOME', 'http://site-example.preview.internal');
define('WP_SITEURL', 'http://site-example.preview.internal');
define('DISABLE_WP_CRON', true);
define('DISALLOW_FILE_MODS', true);
define('WP_HTTP_BLOCK_EXTERNAL', true);
define('ARTEXSEO_PREVIEW_ENABLED', true);
define('ARTEXSEO_PREVIEW_ROOT', '/var/lib/artexseo-preview/mirrors/site-example');
define('ARTEXSEO_PREVIEW_SITE', 'site-example');
define('ARTEXSEO_PREVIEW_THEME', 'managed-classic');
define('ARTEXSEO_PREVIEW_KEY_FILE', '/run/artexseo-preview/site-example.key');
