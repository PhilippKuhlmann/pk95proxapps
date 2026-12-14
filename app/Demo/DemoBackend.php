<?php

namespace App\Demo;

use GuzzleHttp\Promise\PromiseInterface;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;

/**
 * Demo mode: every outgoing HTTP request of ProxApps is answered here instead of leaving the
 * machine. The Proxmox API (/api2/json/…, any host) by DemoProxmox, anything else (release
 * lookups, health checks, PK95 Core) with an empty 404. Installed in AppServiceProvider::boot,
 * so it covers web requests, Livewire updates, queued jobs and artisan commands alike.
 */
class DemoBackend
{
    /** @var list<string> "METHOD url" of every request answered, for the test that nothing left */
    public array $seen = [];

    public function __construct(private readonly DemoProxmox $proxmox) {}

    public static function install(): void
    {
        app()->singletonIf(self::class);
        $backend = app(self::class);
        Http::fake(fn (Request $request) => $backend->respond($request));
    }

    public function respond(Request $request): PromiseInterface
    {
        $this->seen[] = $request->method().' '.$request->url();
        $path = (string) parse_url($request->url(), PHP_URL_PATH);
        if (str_starts_with($path, '/api2/json/')) {
            return $this->proxmox->respond($request, substr($path, strlen('/api2/json')));
        }

        return Http::response(['error' => 'Im Demo-Modus nicht verfügbar.'], 404);
    }
}
