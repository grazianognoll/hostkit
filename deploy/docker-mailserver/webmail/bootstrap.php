#!/usr/local/bin/php
<?php

function validHostname(string $host): bool
{
    $labels = explode('.', $host);
    if (strlen($host) > 253 || count($labels) < 2 || !preg_match('/^[a-z]/', end($labels))) {
        return false;
    }
    foreach ($labels as $label) {
        if (!preg_match('/\A[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\z/', $label)) {
            return false;
        }
    }
    return true;
}

$mail = (string) getenv('HOSTKIT_MAIL_HOST');
$webmail = (string) getenv('HOSTKIT_WEBMAIL_HOST');
if (!validHostname($mail) || !validHostname($webmail) || $webmail === $mail
    || $webmail === strtolower((string) getenv('HOSTKIT_PANEL_HOST'))) {
    fwrite(STDERR, "Set distinct lowercase DNS names without ports for mail and webmail; reserve the webmail name for this service.\n");
    exit(1);
}

$directory = '/var/roundcube/keys';
$key = "$directory/session";
if (!chgrp($directory, 'www-data') || !chmod($directory, 0750)) {
    exit(1);
}
if (!is_file($key)) {
    umask(0077);
    $temporary = tempnam($directory, 'session-');
    if ($temporary === false) {
        exit(1);
    }
    try {
        if (file_put_contents($temporary, base64_encode(random_bytes(32))) !== 44
            || !chgrp($temporary, 'www-data') || !chmod($temporary, 0640)
            || !rename($temporary, $key)) {
            throw new RuntimeException('Cannot persist the Roundcube session key.');
        }
    } finally {
        if (is_file($temporary)) {
            unlink($temporary);
        }
    }
}
if (!preg_match('/\A[A-Za-z0-9+\/]{43}=\z/', (string) file_get_contents($key))) {
    fwrite(STDERR, "Invalid Roundcube session key. Restore the key volume.\n");
    exit(1);
}
