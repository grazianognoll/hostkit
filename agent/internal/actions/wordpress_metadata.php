<?php
// Loaded by the HostKit WP-CLI container before WordPress starts.
WP_CLI::add_wp_hook('pre_http_request', static function ($pre, $args, $url) {
    $parts = parse_url($url);
    $path = $parts['path'] ?? '';
    if (($parts['scheme'] ?? '') !== 'https' || ($parts['host'] ?? '') !== 'api.wordpress.org'
        || isset($parts['port']) || isset($parts['user'])
        || ($args['method'] ?? '') !== 'POST'
        || !in_array($path, ['/plugins/update-check/1.1/', '/themes/update-check/1.1/'], true)) {
        return new WP_Error('hostkit_http_denied', 'Request outside the WordPress.org update services');
    }
    $socket = @stream_socket_client('unix:///run/hostkit/metadata.sock', $errno, $error, 2);
    if (!$socket) {
        WP_CLI::error('WordPress metadata relay unavailable');
    }
    stream_set_timeout($socket, 7);
    $body = is_array($args['body']) ? http_build_query($args['body']) : (string) $args['body'];
    if (strlen($body) > 2097152) {
        fclose($socket);
        WP_CLI::error('WordPress metadata request exceeded limit');
    }
    // HTTP/1.0 requests avoid chunked transfer encoding on the response.
    $request = "POST " . $path . " HTTP/1.0\r\nContent-Length: " . strlen($body) . "\r\n\r\n" . $body;
    while ($request !== '') {
        $written = fwrite($socket, $request);
        if (!$written) {
            fclose($socket);
            WP_CLI::error('WordPress metadata request failed');
        }
        $request = substr($request, $written);
    }
    $response = stream_get_contents($socket, 2101248);
    fclose($socket);
    $lines = explode("\r\n\r\n", $response, 2);
    if (count($lines) !== 2 || !preg_match('/^HTTP\/1\.[01] 200 /', $lines[0])
        || !is_array(json_decode($lines[1], true))) {
        WP_CLI::error('WordPress metadata check failed');
    }
    return ['headers' => [], 'body' => $lines[1], 'response' => ['code' => 200, 'message' => 'OK'],
        'cookies' => [], 'filename' => null];
}, 10, 3);
