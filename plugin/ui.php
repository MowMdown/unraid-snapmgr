<?php
// Serves snapmgr's UI inside Unraid (Unraid's login guards this file).
// The page's assets load from ui/, and its API calls go through api.php
// with Unraid's csrf_token.
$var  = @parse_ini_file("/var/local/emhttp/var.ini") ?: [];
$csrf = $var['csrf_token'] ?? "";
$html = @file_get_contents(__DIR__ . "/ui/index.html");
if ($html === false) { http_response_code(500); exit("snapmgr UI files missing"); }
header("Content-Type: text/html; charset=utf-8");
header("X-Frame-Options: SAMEORIGIN");
header("Content-Security-Policy: frame-ancestors 'self'");
header("Cache-Control: no-store");
$v = rawurlencode(trim(@file_get_contents(__DIR__ . "/VERSION") ?: ""));
$head = '<base href="/plugins/snapmgr/ui/">'
      . '<style>.topbar{display:none}</style>' // Unraid's page has the title
      . '<meta name="snapmgr-proxy" content="/plugins/snapmgr/api.php">'
      . '<meta name="snapmgr-csrf" content="' . htmlspecialchars($csrf, ENT_QUOTES) . '">';
$html = preg_replace('/<head>/i', '<head>' . $head, $html, 1);
// Cache-bust the assets per version.
$html = str_replace(['href="style.css"', 'src="app.js"'], ['href="style.css?v=' . $v . '"', 'src="app.js?v=' . $v . '"'], $html);
echo $html;
