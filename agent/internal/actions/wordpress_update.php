<?php
// WP-CLI core packages can bypass WP_Http, so intercept the upgrader itself.
function hostkit_update_request($method, $path, $body = '', $file = null) {
    if (strlen($path) > 8192 || preg_match('/[\x00-\x20\x7f]/', $path) || strlen($body) > 2097152) {
        WP_CLI::error('Invalid WordPress relay request');
    }
    $socket = @stream_socket_client('unix:///run/hostkit/metadata.sock', $errno, $error, 2);
    if (!$socket) {
        WP_CLI::error('WordPress update relay unavailable');
    }
    stream_set_timeout($socket, 73);
    $request = "$method $path HTTP/1.0\r\nContent-Length: " . strlen($body) . "\r\n\r\n" . $body;
    while ($request !== '') {
        $written = fwrite($socket, $request);
        if (!$written) {
            WP_CLI::error('WordPress relay request failed');
        }
        $request = substr($request, $written);
    }
    $status = fgets($socket, 1024);
    if (!is_string($status) || !preg_match('/^HTTP\/1\.[01] 200 /', $status)) {
        WP_CLI::error('WordPress.org update request failed');
    }
    $size = null;
    while (($line = fgets($socket, 1024)) !== "\r\n") {
        if ($line === false) {
            WP_CLI::error('Invalid WordPress relay response');
        }
        if (preg_match('/^Content-Length: ([0-9]+)\r\n$/i', $line, $matches)) {
            $size = (int) $matches[1];
        }
    }
    if ($file !== null) {
        $written = stream_copy_to_stream($socket, $file, 134217729);
        fclose($socket);
        if ($size === null || $size < 1 || $size > 134217728 || $written !== $size) {
            WP_CLI::error('Incomplete WordPress package download');
        }
        return '';
    }
    $response = stream_get_contents($socket, 2097153);
    fclose($socket);
    if (!is_string($response) || strlen($response) > 2097152 || !is_array(json_decode($response, true))) {
        WP_CLI::error('Invalid WordPress update metadata');
    }
    return $response;
}

WP_CLI::add_wp_hook('pre_http_request', static function ($pre, $args, $url) {
    $parts = parse_url($url);
    $path = $parts['path'] ?? '';
    $method = $args['method'] ?? '';
    $allowed = $method === 'POST' && in_array($path, [
        '/core/version-check/1.7/', '/plugins/update-check/1.1/', '/themes/update-check/1.1/'
    ], true) || $method === 'GET' && $path === '/core/checksums/1.0/';
    if (($parts['scheme'] ?? '') !== 'https' || ($parts['host'] ?? '') !== 'api.wordpress.org'
        || isset($parts['port']) || isset($parts['user']) || !$allowed) {
        return new WP_Error('hostkit_http_denied', 'Request outside the WordPress.org update services');
    }
    if (isset($parts['query'])) {
        $path .= '?' . $parts['query'];
    }
    $form = $args['body'] ?? '';
    $body = is_array($form) ? http_build_query($form) : (string) $form;
    $response = hostkit_update_request($method, $path, $body);
    return ['headers' => [], 'body' => $response, 'response' => ['code' => 200, 'message' => 'OK'],
        'cookies' => [], 'filename' => null];
}, 10, 3);

WP_CLI::add_wp_hook('upgrader_pre_download', static function ($reply, $package) {
    $parts = parse_url($package);
    if (($parts['scheme'] ?? '') !== 'https' || ($parts['host'] ?? '') !== 'downloads.wordpress.org'
        || !isset($parts['path']) || isset($parts['port']) || isset($parts['user'])
        || isset($parts['query']) || isset($parts['fragment'])) {
        WP_CLI::error('Only official WordPress.org packages are supported');
    }
    $path = tempnam('/tmp', 'hostkit-wp-');
    $file = $path === false ? false : fopen($path, 'wb');
    if (!$file) {
        WP_CLI::error('Could not stage WordPress package');
    }
    register_shutdown_function(static function () use ($path) {
        if (is_file($path)) {
            unlink($path);
        }
    });
    hostkit_update_request('GET', '/package' . $parts['path'], '', $file);
    fclose($file);
    return $path;
}, 10, 2);
