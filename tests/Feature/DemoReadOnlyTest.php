<?php

namespace Tests\Feature;

use App\Demo\Demo;
use App\Demo\DemoAllowed;
use App\Demo\DemoReadOnly;
use App\Models\Connection;
use App\Models\Deployment;
use App\Models\NetworkProfile;
use App\Models\User;
use App\Support\Settings;
use Database\Seeders\DemoSeeder;
use Illuminate\Http\Client\Factory as HttpFactory;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\File;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Route;
use Illuminate\Support\Facades\Schema;
use Livewire\Attributes\On;
use Livewire\Component;
use Livewire\Drawer\Utils;
use Livewire\Features\SupportTesting\Testable;
use Livewire\Livewire;
use ReflectionMethod;

/**
 * Visitors of the demo change nothing: every Livewire action and write route is refused unless it
 * is on the short list here.
 */
class DemoReadOnlyTest extends FeatureTestCase
{
    /** Everything a visitor may trigger. Extend it only for actions that store nothing. */
    private const ALLOWED = [
        'Apps\Deploy' => ['loadNodes', 'resetResources', 'setNetMode', 'suggestIp', 'suggestVmid'],
        'ConnectionStatus' => ['refresh'],
        'Connections\Index' => ['test'],
        'Deployments\ContainerStatus' => ['load'],
        'Deployments\Index' => ['gotoPage', 'nextPage', 'previousPage', 'resetPage', 'setPage'],
        'Deployments\Show' => ['refreshLive', 'toggleReveal'],
    ];

    protected function setUp(): void
    {
        parent::setUp();
        config(['pk95proxapps.demo' => true]);
        Http::swap(new HttpFactory(app('events')));
        Demo::bind($this->app);
        Demo::install();
        $this->seed(DemoSeeder::class);
        $this->actingAs(User::query()->where('username', Demo::USERNAME)->sole());
    }

    /** @return list<class-string<Component>> */
    private static function components(): array
    {
        $out = [];
        foreach (File::allFiles(app_path('Livewire')) as $file) {
            $out[] = 'App\\Livewire\\'.str_replace(['/', '.php'], ['\\', ''], $file->getRelativePathname());
        }
        sort($out);

        return $out;
    }

    private function open(string $class): Testable
    {
        $params = [];
        if (method_exists($class, 'mount')) {
            foreach ((new ReflectionMethod($class, 'mount'))->getParameters() as $p) {
                $params += match ($p->getName()) {
                    'app' => ['app' => 'vaultwarden'],
                    'connection' => ['connection' => Connection::query()->findOrFail(1)],
                    'deployment' => ['deployment' => Deployment::query()->findOrFail(1)],
                    'profile' => ['profile' => NetworkProfile::query()->findOrFail(1)],
                    default => [],
                };
            }
        }

        return Livewire::withoutLazyLoading()->test($class, $params);
    }

    /** @return list<string> the methods a browser could call */
    private static function actions(string $class): array
    {
        $methods = array_filter(Utils::getPublicMethodsDefinedBySubClass(new $class),
            fn (string $m) => preg_match('/^(__|(mount|render|boot|booted|hydrate|dehydrate|placeholder|title)$|updat(ing|ed)|queryString)/', $m) !== 1);
        sort($methods);

        return array_values($methods);
    }

    /** @return list<mixed> plausible arguments; services are injected */
    private static function arguments(string $class, string $method): array
    {
        $args = [];
        foreach ((new ReflectionMethod($class, $method))->getParameters() as $p) {
            $type = (string) $p->getType();
            if (class_exists($type)) {
                continue;
            }
            $args[] = match (true) {
                $type === 'int' => $method === 'rollback' ? 7 : 1,
                $type === 'bool' => true,
                $type === 'iterable' => [],
                $p->getName() === 'action' => 'stop',
                $p->getName() === 'pageName' => 'page',
                $p->getName() === 'page' => 2,
                default => 'dhcp',
            };
        }

        return $args;
    }

    /** Everything stored except what DemoReadOnly leaves writable. */
    private static function stored(): string
    {
        $out = [];
        foreach (Schema::getTableListing(schemaQualified: false) as $table) {
            if (! in_array($table, ['sessions', 'cache', 'cache_locks'], true)) {
                $out[$table] = DB::table($table)->get()
                    ->map(fn ($row) => array_diff_key((array) $row, $table === 'users' ? ['remember_token' => 1, 'updated_at' => 1] : []))->all();
            }
        }

        return json_encode($out, JSON_THROW_ON_ERROR);
    }

    private function assertNothingChanged(string $before, string $what): void
    {
        $this->assertSame($before, self::stored(), $what.' changed the database');
        foreach (Http::recorded() as [$request]) {
            $this->assertSame('GET', $request->method(), $what.' sent '.$request->method().' '.$request->url());
        }
    }

    public function test_every_action_without_the_marker_is_refused_and_the_others_change_nothing(): void
    {
        $before = self::stored();
        $allowed = $refused = [];

        foreach (self::components() as $class) {
            $short = substr($class, strlen('App\\Livewire\\'));
            foreach (self::actions($class) as $method) {
                $component = $this->open($class)->call($method, ...self::arguments($class, $method));
                if (DemoReadOnly::allowsCall($component->instance(), $method)) {
                    $allowed[$short][] = $method;
                    $component->assertNotDispatched('notice', kind: 'error', text: Demo::MESSAGE);
                } else {
                    $refused[] = "{$short}::{$method}";
                    $component->assertDispatched('notice', kind: 'error', text: Demo::MESSAGE)->assertNoRedirect();
                }
                $this->assertNothingChanged($before, "{$short}::{$method}");
            }
        }

        $this->assertSame(self::ALLOWED, $allowed);
        foreach (['Apps\Deploy::submit', 'Connections\Form::save', 'Connections\Form::fetchFingerprint', 'Connections\Index::delete',
            'Deployments\Show::action', 'Deployments\Show::cancel', 'Deployments\Show::checkUpdates', 'Deployments\Show::deleteEntry',
            'Deployments\Show::destroyContainer', 'Deployments\Show::rollback', 'Deployments\Show::startUpdate',
            'Settings\Index::deleteProfile', 'Settings\Index::regenerateKey', 'Settings\Index::save', 'Settings\ProfileForm::save',
            'Updates\Index::checkAll', 'Updates\Index::checkOne', 'Updates\Index::saveSettings', 'Updates\Index::update',
            'Updates\Index::updateAll'] as $action) {
            $this->assertContains($action, $refused);
        }
    }

    public function test_markers_say_why_and_forms_can_still_be_filled_in(): void
    {
        foreach (self::components() as $class) {
            $this->assertSame([], DemoReadOnly::lockedHooks(new $class), $class);
            foreach ((new \ReflectionClass($class))->getMethods() as $method) {
                foreach ($method->getAttributes(DemoAllowed::class) as $marker) {
                    $this->assertNotSame('', trim($marker->newInstance()->why), "{$class}::{$method->name}");
                }
            }
        }

        $before = self::stored();
        $this->open('App\Livewire\Apps\Deploy')->set('v.hostname', 'probe')->set('v.net_mode', 'dhcp')->set('v.node', 'pve2')
            ->assertSet('v.hostname', 'probe')->assertSet('v.node', 'pve2')
            ->call('submit')->assertDispatched('notice', kind: 'error', text: Demo::MESSAGE)->assertSet('v.hostname', 'probe');
        $this->open('App\Livewire\Deployments\Index')->set('status', 'failed')->assertSee('Immich')->assertDontSee('Vaultwarden');
        $this->open('App\Livewire\Apps\Index')->set('search', 'vault')->assertSee('Vaultwarden')->assertDontSee('Immich');
        $this->open('App\Livewire\Settings\Index')->set('timezone', 'UTC')->assertSet('timezone', 'UTC');
        $this->assertNothingChanged($before, 'filling in forms');
    }

    public function test_a_new_component_is_locked_without_extra_code(): void
    {
        $component = new class extends Component
        {
            public string $name = '';

            public function updatedName(): void
            {
                Settings::put('timezone', 'UTC');
            }

            public function store(): void
            {
                Settings::put('timezone', 'UTC');
            }

            #[On('store-it')]
            public function listen(): void
            {
                Settings::put('timezone', 'UTC');
            }

            #[DemoAllowed('wrong marker: it writes')]
            public function mislabelled(): void
            {
                Settings::put('timezone', 'UTC');
            }

            public function render(): string
            {
                return '<div></div>';
            }
        };
        $before = self::stored();

        $this->assertFalse(DemoReadOnly::allowsCall($component, 'store'));
        $this->assertFalse(DemoReadOnly::allowsCall($component, 'setPage'));
        Livewire::test($component::class)->call('store')->assertDispatched('notice', kind: 'error', text: Demo::MESSAGE);
        Livewire::test($component::class)->set('name', 'x')->assertForbidden();
        Livewire::test($component::class)->dispatch('store-it')->assertForbidden();
        // The database guard catches a wrong marker
        app(DemoReadOnly::class)->guard(fn () => Livewire::test($component::class)->call('mislabelled')
            ->assertDispatched('notice', kind: 'error', text: Demo::MESSAGE));

        $this->assertNothingChanged($before, 'the new component');
    }

    public function test_every_write_route_is_refused_except_signing_in_and_out(): void
    {
        $before = self::stored();
        $open = [];
        foreach (Route::getRoutes()->getRoutes() as $route) {
            foreach (array_diff($route->methods(), ['GET', 'HEAD', 'OPTIONS']) as $method) {
                if ($route->named(...DemoReadOnly::ROUTES)) {
                    $open[] = $route->getName();

                    continue;
                }
                $uri = '/'.preg_replace('/\{[^}]+\}/', str_contains($route->uri(), '{component}') ? 'dashboard' : '1', $route->uri());
                $response = $this->json($method, $uri, ['name' => 'x', 'password' => 'something-new-1']);
                if ($route->getName() === 'passkey.destroy') {
                    $response->assertNotFound();   // the demo has no passkeys: the lookup comes first
                } else {
                    $response->assertForbidden()->assertJson(['error' => Demo::MESSAGE]);
                }
                $this->assertNothingChanged($before, $method.' '.$uri);
            }
        }
        sort($open);
        $this->assertSame(['default-livewire.update', 'login.store', 'logout'], $open);
        $this->assertAuthenticated();
    }

    public function test_a_page_that_writes_is_stopped_by_the_database_guard(): void
    {
        Route::middleware('web')->get('/writes-on-get', fn () => Settings::put('timezone', 'UTC'));
        $before = self::stored();

        $this->getJson('/writes-on-get')->assertForbidden()->assertJson(['error' => Demo::MESSAGE]);
        $this->assertNothingChanged($before, 'a GET page');

        // outside of a web request (seeder, scheduler, queue worker) writing works
        Settings::put('timezone', 'UTC');
        $this->assertSame('UTC', Settings::get('timezone'));
    }

    public function test_the_database_guard_allows_only_sessions_cache_and_the_remember_token(): void
    {
        foreach (['select * from "users"', 'insert into "cache" ("key") values (?)', 'update "sessions" set "payload" = ?', 'delete from "cache_locks" where 1',
            'update "users" set "remember_token" = ? where "id" = ?', 'update "users" set "remember_token" = ?, "updated_at" = ? where "id" = ?'] as $sql) {
            $this->assertTrue(DemoReadOnly::allowsQuery($sql), $sql);
        }
        foreach (['update "users" set "password" = ? where "id" = ?', 'update "users" set "remember_token" = ?, "password" = ? where "id" = ?',
            'insert into "jobs" ("queue") values (?)', 'delete from "deployments"', 'drop table "cache"', 'with x as (select 1) delete from "settings"',
            'replace into "settings" values (1)'] as $sql) {
            $this->assertFalse(DemoReadOnly::allowsQuery($sql), $sql);
        }
    }

    public function test_signing_in_with_remember_and_out_still_works(): void
    {
        auth()->logout();
        $this->post('/login', ['username' => Demo::USERNAME, 'password' => Demo::PASSWORD, 'remember' => '1'])->assertRedirect(route('dashboard'));
        $this->assertAuthenticated();
        $this->post('/logout')->assertRedirect(route('login'));
        $this->assertGuest();
    }

    public function test_without_demo_mode_nothing_is_locked(): void
    {
        $this->refreshApplication();   // as configured for tests: no demo

        $this->assertFalse(Demo::enabled());
        $this->assertFalse($this->app->bound(DemoReadOnly::class));
    }
}
