<?php
// Returns the last 500 lines of a snapmgr log as plain text.
$logs = [
  "autosnap" => "/var/log/snapmgr-autosnap.log",
  "service"  => "/var/log/snapmgr.log",
];
header("Content-Type: text/plain; charset=utf-8");
$file = $logs[$_GET['log'] ?? ''] ?? null;
if (!$file || !is_file($file)) exit;
echo shell_exec("tail -n 500 " . escapeshellarg($file));
