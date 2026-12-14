<?php

namespace Tests\Feature;

use App\Demo\Demo;
use App\Demo\DemoBackend;
use App\Demo\DemoProxmox;
use App\Demo\DemoSshRunner;
use App\Livewire\Apps\Deploy;
use App\Livewire\Connections\Form as ConnectionForm;
use App\Livewire\Connections\Index as ConnectionsIndex;
use App\Livewire\ConnectionStatus;
use App\Livewire\Dashboard;
use App\Livewire\Deployments\ContainerStatus;
use App\Livewire\Deployments\Show;
use App\Models\Connection;
use App\Models\Deployment;
use App\Models\User;
use App\Services\Proxmox\ProxmoxException;
use App\Services\Proxmox\Tls;
use App\Services\Ssh\SshException;
use App\Services\Ssh\SshRunner;
use App\Support\PortProbe;
use Database\Seeders\DemoSeeder;
use Illuminate\Http\Client\Factory as HttpFactory;
use Illuminate\Http\Client\Request;
use Illuminate\Http\Client\Response;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Process;
use Livewire\Livewire;

/**
 * Demo mode (PK95_DEMO=1): sample data, everything works, nothing leaves the app.
 */
class DemoModeTest extends FeatureTestCase
{
    protected function setUp(): void
    {
        parent::setUp();
        config(['pk95proxapps.demo' => true]);
        Http::swap(new HttpFactory(app('events')));   // only the demo backend answers
        Demo::bind($this->app);
        Demo::install();
        $this->seed(DemoSeeder::class);
    }

    private function signInDemo(): User
    {
        $user = User::query()->where('username', Demo::USERNAME)->sole();
        $this->actingAs($user);

        return $user;
    }

    /** Every request was answered by the demo (Proxmox at the demo address, anything else a 404 from it). */
    private function assertNothingLeft(): void
    {
        $recorded = Http::recorded();
        $this->assertNotEmpty($recorded);
        foreach ($recorded as [$request, $response]) {
            /** @var Request $request */
            /** @var Response $response */
            $this->assertStringStartsWith(DemoProxmox::URL.'/api2/json/', $request->url(), $request->url());
            $this->assertNotSame(501, $response->status(), 'not covered by the demo: '.$request->method().' '.$request->url());
        }
        $this->assertSame(count($recorded), count(app(DemoBackend::class)->seen));
        Process::assertDidntRun(fn ($process) => ! str_contains(implode(' ', (array) $process->command), 'ping'));
    }

    public function test_login_shows_the_demo_account_and_every_page_shows_the_banner(): void
    {
        $this->get('/login')->assertOk()->assertSee('data-demo-login', false)
            ->assertSee(Demo::USERNAME)->assertSee(Demo::PASSWORD);
        $this->post('/login', ['username' => Demo::USERNAME, 'password' => Demo::PASSWORD])->assertRedirect(route('dashboard'));

        foreach (['/', '/apps', '/apps/vaultwarden', '/deployments', '/deployments/1', '/deployments/6', '/deployments/7',
            '/updates', '/settings', '/connections', '/connections/1/edit', '/profile'] as $page) {
            $this->get($page)->assertOk()->assertSee('data-demo-banner', false);
        }
        $this->get('/deployments')->assertSee('nextcloud')->assertSee('192.168.10.51')->assertSee('Immich');
        $this->get('/updates')->assertSee('11.7.0');
    }

    public function test_the_sample_cluster_answers_and_nothing_leaves(): void
    {
        $this->signInDemo();

        Livewire::test(Dashboard::class)->assertOk();
        Livewire::withoutLazyLoading()->test(ConnectionStatus::class, ['connection' => Connection::query()->find(1)])->assertOk()->assertSee('9.1.2');
        Livewire::test(ConnectionsIndex::class)->call('test', 1)->assertDispatched('notice');
        Livewire::withoutLazyLoading()->test(ContainerStatus::class, ['deployment' => Deployment::query()->find(2)])->assertSee('läuft');

        $this->assertNothingLeft();
    }

    public function test_deploying_adds_a_sample_container(): void
    {
        $this->signInDemo();

        Livewire::test(Deploy::class, ['app' => 'stirling-pdf'])
            ->assertSet('apiError', null)
            ->assertSet('v.node', 'pve1')
            ->assertSet('v.ip', '192.168.10.50')
            ->set('v.hostname', 'pdf2')
            ->call('submit')
            ->assertHasNoErrors();

        $d = Deployment::query()->latest('id')->firstOrFail();
        $this->assertSame(['success', 'pdf2', '192.168.10.50'], [$d->status, $d->hostname, $d->ip]);
        $this->assertTrue($d->logs()->where('message', 'like', '%Beispiel-Container%')->exists());
        $guests = collect(Connection::query()->find(1)->client(5)->guests());
        $this->assertSame('running', $guests->firstWhere('vmid', $d->vmid)['status']);

        $this->assertNothingLeft();
    }

    public function test_container_actions_updates_and_removal_work_on_the_samples(): void
    {
        $this->signInDemo();
        $vault = Deployment::query()->find(2);

        Livewire::test(Show::class, ['deployment' => $vault])->call('action', 'stop')->assertHasNoErrors();
        $this->assertSame('stopped', DemoProxmox::state(202));
        Livewire::test(Show::class, ['deployment' => $vault])->call('action', 'start');
        $this->assertSame('running', DemoProxmox::state(202));

        $nextcloud = Deployment::query()->find(1);
        Livewire::test(Show::class, ['deployment' => $nextcloud])->call('startUpdate');
        $nextcloud->refresh();
        $this->assertSame(['11.7.0', 0], [$nextcloud->app_version, $nextcloud->os_updates]);
        $this->assertSame('success', $nextcloud->updateRuns()->latest('id')->value('status'));
        Livewire::test(Show::class, ['deployment' => $nextcloud])->call('checkUpdates');

        Livewire::test(Show::class, ['deployment' => $vault])->call('destroyContainer');
        $this->assertSame('removed', $vault->refresh()->status);
        $this->assertSame('destroyed', DemoProxmox::state(202));

        $this->assertNothingLeft();
    }

    public function test_password_passkeys_and_proxmox_credentials_are_locked(): void
    {
        $user = $this->signInDemo();
        $before = $user->password;

        $this->postJson('/profile', ['current' => Demo::PASSWORD, 'password' => 'something-new-1', 'password2' => 'something-new-1'])
            ->assertForbidden()->assertJson(['error' => Demo::MESSAGE]);
        $this->from('/profile')->post('/profile', ['current' => Demo::PASSWORD, 'password' => 'something-new-1', 'password2' => 'something-new-1'])
            ->assertRedirect('/profile')->assertSessionHas('error', Demo::MESSAGE);
        $this->assertSame($before, $user->refresh()->password);

        $this->postJson('/profile/confirm', ['password' => Demo::PASSWORD])->assertForbidden();
        $this->getJson('/user/passkeys/options')->assertForbidden();
        $this->postJson('/user/passkeys', ['name' => 'x'])->assertForbidden();
        $this->get('/profile')->assertSee('Passkeys sind in der Demo abgeschaltet.')->assertDontSee('Passkey hinzufügen');

        Livewire::test(ConnectionForm::class, ['connection' => Connection::query()->find(1)])
            ->set('name', 'Geändert')->call('save')->assertDispatched('notice');
        Livewire::test(ConnectionsIndex::class)->call('delete', 1)->assertDispatched('notice');
        $this->assertSame('Proxmox-Cluster Musterstadt', Connection::query()->find(1)->name);

        $this->expectException(ProxmoxException::class);
        Tls::inspect('https://192.0.2.2:8006');
    }

    public function test_ssh_and_port_probes_never_leave(): void
    {
        $this->assertInstanceOf(DemoSshRunner::class, app(SshRunner::class));
        $this->assertFalse(PortProbe::open('192.0.2.51', 22));
        $this->expectException(SshException::class);
        app(SshRunner::class)->connect('192.0.2.51');
    }

    public function test_demo_mode_is_off_under_core_and_without_the_variable(): void
    {
        $read = function (array $env): bool {
            foreach ($env as $k => $v) {
                putenv("{$k}={$v}");
            }
            try {
                return (require config_path('pk95proxapps.php'))['demo'];
            } finally {
                foreach (array_keys($env) as $k) {
                    putenv($k);
                }
            }
        };

        $this->assertTrue($read(['PK95_DEMO' => 'yes']));
        $this->assertFalse($read(['PK95_DEMO' => '0']));
        $this->assertFalse($read(['PK95_DEMO' => '1', 'PK95_CORE_MODE' => '1']));
    }
}
