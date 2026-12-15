<?php

namespace App\Http\Middleware;

use App\Demo\Demo;
use Closure;
use Illuminate\Http\Request;
use Symfony\Component\HttpFoundation\Response;

/**
 * Locked in the demo including reading: managing passkeys, whose options are a GET request
 * (config/passkeys.php). Write requests are refused everywhere by DemoReadOnly.
 */
class DemoLocked
{
    public function handle(Request $request, Closure $next): Response
    {
        return Demo::enabled() ? Demo::refuse() : $next($request);
    }
}
