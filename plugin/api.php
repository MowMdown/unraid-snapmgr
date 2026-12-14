<?php
// Passes the snapmgr UI's API calls on to snapmgr, which listens on
// 127.0.0.1 only. Unraid's login guards this file. Changes come as a
// POST carrying Unraid's csrf_token (form field, checked by Unraid, and
// a header checked here), so other sites can't make them.
//   GET  api.php?path=/api/...
//   POST api.php  csrf_token, method (POST|PUT|DELETE), path, body (JSON)
header("Content-Type: application/json");
header("Cache-Control: no-store");
function fail($code, $msg) { http_response_code($code); echo json_encode(["error" => $msg]); exit; }

$var  = @parse_ini_file("/var/local/emhttp/var.ini") ?: [];
$csrf = $var['csrf_token'] ?? "";
$sent = $_SERVER['HTTP_X_SNAPMGR_CSRF'] ?? "";
if ($csrf === "" || !hash_equals($csrf, $sent)) fail(403, "bad or missing csrf token (reload the page)");

$cfg  = @parse_ini_file("/boot/config/plugins/snapmgr/snapmgr.cfg") ?: [];
$port = (isset($cfg['PORT']) && ctype_digit($cfg['PORT'])) ? $cfg['PORT'] : "7890";

$post   = ($_SERVER['REQUEST_METHOD'] ?? "") === "POST";
$path   = $post ? ($_POST['path'] ?? "") : ($_GET['path'] ?? "");
$method = $post ? strtoupper($_POST['method'] ?? "POST") : "GET";
$body   = $post ? ($_POST['body'] ?? "") : "";
if (!preg_match('#^/api/[A-Za-z0-9/_.-]+(\?[A-Za-z0-9%=&_.!~*\'()-]*)?$#', $path) || strpos($path, "..") !== false) fail(400, "bad path");
if (!in_array($method, $post ? ["POST", "PUT", "DELETE"] : ["GET"], true)) fail(405, "bad method");

set_time_limit(0);
$ch = curl_init("http://127.0.0.1:$port$path");
curl_setopt_array($ch, [
  CURLOPT_CUSTOMREQUEST  => $method,
  CURLOPT_RETURNTRANSFER => true,
  CURLOPT_CONNECTTIMEOUT => 5,
  CURLOPT_TIMEOUT        => 3600,
  CURLOPT_HTTPHEADER     => ["Content-Type: application/json"],
]);
if ($body !== "") curl_setopt($ch, CURLOPT_POSTFIELDS, $body);
$out = curl_exec($ch);
if ($out === false) fail(502, "snapmgr isn't running (it starts with the array; Apply under Settings starts it now)");
http_response_code(curl_getinfo($ch, CURLINFO_RESPONSE_CODE) ?: 502);
echo $out;
