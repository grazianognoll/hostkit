<?php

$options = stream_context_create(['http' => [
    'timeout' => 3,
    'follow_location' => 0,
    'header' => 'Host: ' . getenv('HOSTKIT_WEBMAIL_HOST'),
]]);
$page = @file_get_contents('http://127.0.0.1/', false, $options);
exit(is_string($page) && str_contains($page, 'name="_user"') ? 0 : 1);
