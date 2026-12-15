<?php

namespace App\Demo;

use App\Services\Deploy\DeploymentRunner;
use App\Services\Ssh\SshRunner;
use App\Services\Updates\UpdateChecker;
use App\Services\Updates\UpdateRunner;
use Illuminate\Contracts\Foundation\Application;
use Illuminate\Support\Facades\Process;
use Symfony\Component\HttpFoundation\Response;

/**
 * Demo mode (config pk95proxapps.demo, PK95_DEMO=1, ignored under PK95 Core): the app touches
 * nothing outside itself. Proxmox answers from DemoProxmox, deployments and updates run as
 * DemoDeploymentRunner / DemoUpdateRunner / DemoUpdateChecker, SSH, ping and port probes are
 * off. Visitors can look at everything but change nothing (DemoReadOnly, MESSAGE).
 */
final class Demo
{
    public const MESSAGE = 'In der Demo nicht möglich.';

    public const USERNAME = 'demo';

    public const PASSWORD = 'pk95-demo-2026';

    public static function enabled(): bool
    {
        return (bool) config('pk95proxapps.demo');
    }

    /** AppServiceProvider::register: the demo variants of everything that reaches outside. */
    public static function bind(Application $app): void
    {
        $app->bind(DeploymentRunner::class, DemoDeploymentRunner::class);
        $app->bind(UpdateChecker::class, DemoUpdateChecker::class);
        $app->bind(UpdateRunner::class, DemoUpdateRunner::class);
        $app->bind(SshRunner::class, DemoSshRunner::class);
    }

    /** AppServiceProvider::boot: every HTTP request and process of this PHP process stays inside. */
    public static function install(): void
    {
        DemoBackend::install();
        DemoReadOnly::install();
        // ping (Ipam) finds every address free; nothing else runs processes
        Process::fake(['*' => Process::result(exitCode: 1)]);
    }

    /** The answer for a locked route: 403 {"error": MESSAGE} or back with the message. */
    public static function refuse(): Response
    {
        $request = request();
        if ($request->expectsJson() || $request->hasHeader('X-Livewire')) {
            return response()->json(['error' => self::MESSAGE, 'message' => self::MESSAGE], 403);
        }

        return back()->with('error', self::MESSAGE);
    }
}
