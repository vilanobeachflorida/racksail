<?php
// Written by Racksail's performance module, which reads the OPcache's
// statistics of each PHP site through it. It shows nothing else.
header('Content-Type: application/json');
header('Cache-Control: no-store');
$status = function_exists('opcache_get_status') ? @opcache_get_status(false) : false;
$config = function_exists('opcache_get_configuration') ? @opcache_get_configuration() : false;
$directives = null;
if (is_array($config) && isset($config['directives'])) {
	$d = $config['directives'];
	$directives = array(
		'memory_consumption' => isset($d['opcache.memory_consumption']) ? $d['opcache.memory_consumption'] : null,
		'max_accelerated_files' => isset($d['opcache.max_accelerated_files']) ? $d['opcache.max_accelerated_files'] : null,
		'validate_timestamps' => isset($d['opcache.validate_timestamps']) ? $d['opcache.validate_timestamps'] : null,
	);
}
echo json_encode(array('status' => $status ? $status : null, 'directives' => $directives));
