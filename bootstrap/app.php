<?php

use App\Http\Middleware\CoreModeBlocksWeb;
use App\Http\Middleware\DemoReadOnly;
use App\Http\Middleware\SecurityHeaders;
use App\Http\Middleware\TrustProxies;
use App\Models\User;
use Illuminate\Foundation\Application;
use Illuminate\Foundation\Configuration\Exceptions;
use Illuminate\Foundation\Configuration\Middleware;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\Route;
use Webauthn\Exception\WebauthnException;

$app = Application::configure(basePath: dirname(__DIR__))
    ->withRouting(
        web: __DIR__.'/../routes/web.php',
        commands: __DIR__.'/../routes/console.php',
        health: '/up',
        // PK95 Core: /core/* and /api/bridge/* with the service token, outside the web group.
        then: fn () => Route::middleware('api')->group(__DIR__.'/../routes/core.php'),
    )
    ->withMiddleware(function (Middleware $middleware): void {
        // Core mode: the own web interface is off (prepend: before session and login redirects).
        $middleware->web(prepend: [CoreModeBlocksWeb::class]);
        // The bridge carries Livewire state from PK95 Core verbatim: "" must stay "" (typed
        // string properties) and secrets must not be trimmed.
        $isBridge = fn (Request $request) => $request->is('api/bridge/*');
        $middleware->convertEmptyStringsToNull(except: [$isBridge]);
        $middleware->trimStrings(except: [$isBridge]);
        // A fresh installation has no account yet: send everybody to the first-run page.
        $middleware->redirectGuestsTo(fn () => User::query()->exists() ? route('login') : route('setup'));
        $middleware->redirectUsersTo('/');
        $middleware->web(append: [SecurityHeaders::class, DemoReadOnly::class]);
        // Forwarded headers only from the proxies in TRUSTED_PROXIES (read via config at request time).
        $middleware->replace(Illuminate\Http\Middleware\TrustProxies::class, TrustProxies::class);
    })
    ->withExceptions(function (Exceptions $exceptions): void {
        $exceptions->shouldRenderJsonWhen(
            fn (Request $request) => $request->is('api/*') || $request->expectsJson(),
        );
        // An answer of the browser that does not fit (other address, old challenge) is no server error,
        // and it stays out of the log: no part of a passkey answer is written anywhere.
        $exceptions->dontReport(WebauthnException::class);
        $exceptions->render(fn (WebauthnException $e) => response()->json(['message' => 'Der Passkey wurde nicht angenommen.'], 422));
    })->create();

// Demo mode in the image (docker/entrypoint.sh): storage lives in a temporary directory, never in the
// data volume. php-fpm starts without the environment, hence the file.
if (is_file(__DIR__.'/cache/demo-storage')) {
    $app->useStoragePath(trim((string) file_get_contents(__DIR__.'/cache/demo-storage')));
}

return $app;
