<?php

$mail = getenv('HOSTKIT_MAIL_HOST');
$config['imap_host'] = 'ssl://' . $mail . ':993';
$config['smtp_host'] = 'tls://' . $mail . ':587';
$config['smtp_user'] = '%u';
$config['smtp_pass'] = '%p';
$tls = ['ssl' => [
    'verify_peer' => true,
    'verify_peer_name' => true,
    'peer_name' => $mail,
    'crypto_method' => STREAM_CRYPTO_METHOD_TLSv1_2_CLIENT | STREAM_CRYPTO_METHOD_TLSv1_3_CLIENT,
]];
$config['imap_conn_options'] = $tls;
$config['smtp_conn_options'] = $tls;

$config['use_https'] = true;
$config['session_samesite'] = 'Lax';
ini_set('session.cookie_httponly', '1');
ini_set('session.cookie_secure', '1');
$config['cipher_method'] = 'AES-256-CBC';
$config['des_key'] = base64_decode(file_get_contents('/var/roundcube/keys/session'), true);

$config['enable_installer'] = false;
$config['plugins'] = [];
$config['enable_spellcheck'] = false;
