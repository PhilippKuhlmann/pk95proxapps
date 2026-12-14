<?php

namespace App\Http\Middleware;

use App\Demo\Demo;
use Closure;
use Illuminate\Http\Request;
use Symfony\Component\HttpFoundation\Response;

/**
 * Locked in the demo: changing the password and managing passkeys (403 {"error": …} or back
 * with the message as a toast).
 */
class DemoLocked
{
    public function handle(Request $request, Closure $next): Response
    {
        return Demo::enabled() ? Demo::refuse() : $next($request);
    }
}
