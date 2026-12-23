<?php

declare(strict_types=1);

function fail(int $status, string $message): never
{
    http_response_code($status);
    header('Content-Type: text/plain; charset=UTF-8');
    header('Cache-Control: no-store');
    echo $message;
    exit;
}

if (($_SERVER['REQUEST_METHOD'] ?? '') !== 'POST') {
    fail(405, 'Use the HostKit panel to open webmail.');
}

$token = (string) ($_POST['token'] ?? '');
$secret = (string) getenv('HOSTKIT_WEBMAIL_SSO_SECRET');
$redeem = (string) getenv('HOSTKIT_WEBMAIL_REDEEM_URL');
if ($token === '' || strlen($secret) < 32 || $redeem === '' || !preg_match('#^https://#', $redeem)) {
    fail(503, 'Webmail SSO is not configured.');
}

$payload = json_encode(['token' => $token], JSON_UNESCAPED_SLASHES);
$context = stream_context_create(['http' => [
    'method' => 'POST',
    'header' => "Content-Type: application/json\r\nX-HostKit-Webmail-SSO: {$secret}\r\n",
    'content' => $payload,
    'timeout' => 5,
    'ignore_errors' => true,
    'follow_location' => 0,
]]);
$raw = @file_get_contents($redeem, false, $context);
$result = is_string($raw) ? json_decode($raw, true) : null;
$mailbox = is_array($result) ? (string) ($result['mailbox'] ?? '') : '';
if (!preg_match('/\A[a-z0-9_+%-]+(?:\.[a-z0-9_+%-]+)*@[a-z0-9.-]+\.[a-z]{2,}\z/', $mailbox)) {
    fail(401, 'This webmail sign-in link is invalid or has expired. Return to HostKit and try again.');
}

$master = hash_hmac('sha256', 'hostkit-webmail-master-v1', $secret);
define('INSTALL_PATH', '/var/www/html/');
require_once INSTALL_PATH . 'program/include/iniset.php';
$rcmail = rcmail::get_instance();
$host = (string) $rcmail->config->get('imap_host');
if (!$rcmail->login($mailbox . '*hostkit-webmail', $master, $host, false)) {
    fail(401, 'Roundcube could not open this mailbox.');
}

$user = $rcmail->user;
if ($user) {
    $identity = $user->get_identity();
    if (is_array($identity) && isset($identity['identity_id'])) {
        $user->update_identity($identity['identity_id'], [
            'email' => $mailbox,
            'name' => $mailbox,
        ]);
    }
}

header('Cache-Control: no-store');
header('Location: ./?_task=mail');
exit;
