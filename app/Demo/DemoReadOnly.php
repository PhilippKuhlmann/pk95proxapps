<?php

namespace App\Demo;

use Closure;
use Illuminate\Http\Request;
use Illuminate\Routing\Events\RouteMatched;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Event;
use Livewire\Component;
use Livewire\Features\SupportEvents\SupportEvents;
use Livewire\WithPagination;
use ReflectionClass;
use ReflectionMethod;

use function Livewire\before;

/**
 * The demo is read-only, deny by default: a new action, hook or route is locked without any
 * extra code. Three layers:
 *
 *  1. Livewire: every call is refused with a toast unless the method carries #[DemoAllowed];
 *     property updates are refused if the component has an updating/updated hook without it.
 *  2. Routes: every POST/PUT/PATCH/DELETE except ROUTES gets 403 (middleware DemoReadOnly).
 *  3. Database: during a web request only sessions, cache and the remember token can be written,
 *     whatever the code above lets through.
 */
final class DemoReadOnly
{
    /** Write routes that stay open: signing in and out, and Livewire itself (layer 1). */
    public const ROUTES = ['login.store', 'logout', '*livewire.update'];

    /** Livewire's own actions: re-render, set properties (see the update hook), mount a lazy component. */
    public const MAGIC = ['$refresh', '$set', '$sync', '$commit', '__lazyLoad'];

    /** From Livewire's WithPagination: only change the page number in the component. */
    public const PAGING = ['previousPage', 'nextPage', 'gotoPage', 'setPage', 'resetPage'];

    private const READS = '/^\s*(select|pragma|explain)\b/i';

    private const WRITES = [
        '/^\s*(insert (or ignore )?into|update|delete from) "(sessions|cache|cache_locks)"/i',
        '/^\s*update "users" set "remember_token" = \?(, "updated_at" = \?)? where /i',
    ];

    private bool $guarding = false;

    public static function install(): void
    {
        $self = new self;
        app()->instance(self::class, $self);

        // "before": Livewire runs event listeners and lazy mounts inside its own call hook
        before('call', function (Component $component, string $method, array $params, $context, Closure $returnEarly) {
            if (self::allowsCall($component, $method, $params)) {
                return;
            }
            if ($method === '__dispatch') {
                throw new DemoRefused;   // an early return would not stop the listener
            }
            self::toast($component);
            $returnEarly();
        });
        before('update', function (Component $component) {
            if (self::lockedHooks($component) !== []) {
                throw new DemoRefused;
            }
        });
        // Refused deeper inside an action (database guard): the toast instead of an error page
        before('exception', function ($target, $e, Closure $stopPropagation) {
            if ($e instanceof DemoRefused && $target instanceof Component) {
                self::toast($target);
                $stopPropagation();
            }
        });

        // Routes outside the web group do not run the middleware
        Event::listen(RouteMatched::class, function (RouteMatched $event) {
            if (! in_array('web', $event->route->middleware(), true) && ! self::allowsRequest($event->request)) {
                throw new DemoRefused;
            }
        });

        DB::connection()->beforeExecuting(function (string $query) use ($self) {
            if ($self->guarding && ! self::allowsQuery($query)) {
                throw new DemoRefused;
            }
        });
    }

    /**
     * Run a web request with the database guard on (queue worker, scheduler and seeder work without).
     *
     * @template T
     *
     * @param  Closure(): T  $callback
     * @return T
     */
    public function guard(Closure $callback): mixed
    {
        $this->guarding = true;
        try {
            return $callback();
        } finally {
            $this->guarding = false;
        }
    }

    public static function allowsRequest(Request $request): bool
    {
        return $request->isMethodSafe() || $request->routeIs(...self::ROUTES);
    }

    public static function allowsQuery(string $query): bool
    {
        foreach ([self::READS, ...self::WRITES] as $pattern) {
            if (preg_match($pattern, $query) === 1) {
                return true;
            }
        }

        return false;
    }

    /** @param  array<int, mixed>  $params */
    public static function allowsCall(Component $component, string $method, array $params = []): bool
    {
        if ($method === '__dispatch') {
            $event = $params[0] ?? null;
            if (! in_array($event, SupportEvents::getListenerEventNames($component), true)) {
                return true;   // no listener: Livewire answers with its own error
            }
            $method = SupportEvents::getListenerMethodName($component, $event);
        }
        if (in_array($method, self::MAGIC, true)) {
            return true;
        }
        if (! method_exists($component, $method)) {
            return false;
        }
        $reflection = new ReflectionMethod($component, $method);

        return $reflection->getAttributes(DemoAllowed::class) !== []
            // Livewire's own paging, not a method of the same name in the component
            || (in_array($method, self::PAGING, true)
                && $reflection->getFileName() === (new ReflectionMethod(WithPagination::class, $method))->getFileName());
    }

    /**
     * The updating/updated hooks of a component that are not marked.
     *
     * @return list<string>
     */
    public static function lockedHooks(Component $component): array
    {
        $locked = [];
        foreach ((new ReflectionClass($component))->getMethods() as $method) {
            if (preg_match('/^updat(ing|ed)/i', $method->name) === 1 && $method->getAttributes(DemoAllowed::class) === []) {
                $locked[] = $method->name;
            }
        }

        return $locked;
    }

    private static function toast(Component $component): void
    {
        $component->dispatch('notice', kind: 'error', text: Demo::MESSAGE);
    }
}
