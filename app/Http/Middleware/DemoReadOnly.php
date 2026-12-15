<?php

namespace App\Http\Middleware;

use App\Demo\Demo;
use App\Demo\DemoReadOnly as Rules;
use Closure;
use Illuminate\Http\Request;
use Symfony\Component\HttpFoundation\Response;

/**
 * Demo mode, for the whole web group: write requests are refused (except signing in and out and
 * Livewire), everything else runs with the database guard on. See App\Demo\DemoReadOnly.
 */
class DemoReadOnly
{
    public function handle(Request $request, Closure $next): Response
    {
        if (! Demo::enabled()) {
            return $next($request);
        }

        return Rules::allowsRequest($request)
            ? app(Rules::class)->guard(fn () => $next($request))
            : Demo::refuse();
    }
}
