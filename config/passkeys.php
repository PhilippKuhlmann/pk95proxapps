<?php

use App\Http\Middleware\DemoLocked;

/*
 * Passkeys (laravel/passkeys). A passkey belongs to one domain, the host of APP_URL, and works only
 * on exactly that address: https, or http on localhost. An IP address cannot have passkeys. The
 * address never comes from the request, so a forged Host header changes nothing.
 */
$url = parse_url((string) env('APP_URL', 'http://localhost')) ?: [];
$scheme = strtolower($url['scheme'] ?? 'http');
$host = strtolower($url['host'] ?? 'localhost');
$port = $url['port'] ?? null;
$defaultPort = $scheme === 'https' ? 443 : 80;

return [

    'relying_party_id' => $host,

    // as the browser reports it: no path, no default port
    'allowed_origins' => [$scheme.'://'.$host.($port !== null && $port !== $defaultPort ? ':'.$port : '')],

    'user_handle_secret' => (string) env('APP_KEY', ''),

    // two minutes: signing in with a phone (QR code) takes a moment
    'timeout' => 120000,

    'guard' => 'web',

    'middleware' => ['web'],

    // Adding and removing passkeys needs the password again (POST /profile/confirm), so an open
    // session alone cannot leave a permanent key behind.
    // Demo mode: locked (403).
    'management_middleware' => [DemoLocked::class, 'password.confirm:profile.edit'],

    // per client: the login page asks for options on every load (suggestions in the user name field)
    'throttle' => 'throttle:30,1',

    'redirect' => '/',

];
