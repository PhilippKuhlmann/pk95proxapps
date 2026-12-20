<?php

// Runs inside PK95 ProxApps 1.7 for the test of the way to 2.0 and back (internal/web/upgrade_test.go):
//   php old.php seed <url> <fingerprint> <pin> <secret>   sample data in every table, sample values only
//   php old.php remove <id>…                              queues removals, as the button does
//   php old.php action <id> <action>                      container action, as the button does
//   php old.php change                                    changes something after the way back
//   php old.php dump                                      everything 1.7 reads, as JSON, secrets decrypted

use App\Jobs\RemoveContainer;
use App\Jobs\RunDeployment;
use App\Jobs\RunUpdate;
use App\Models\Connection;
use App\Models\Deployment;
use App\Models\DeploymentLog;
use App\Models\NetworkProfile;
use App\Models\UpdateRun;
use App\Models\User;
use App\Services\Deploy\ContainerManager;
use App\Services\Deploy\DeploymentLogger;
use App\Support\Settings;
use Illuminate\Contracts\Console\Kernel;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\DB;

$root = getenv('PK95_ROOT') ?: '/app';
require $root.'/vendor/autoload.php';
$laravel = require $root.'/bootstrap/app.php';
$laravel->make(Kernel::class)->bootstrap();

$args = array_slice($argv, 2);
$out = match ($argv[1] ?? '') {
    'seed' => seed(...$args),
    'remove' => array_map(function (string $id) {
        RemoveContainer::start(Deployment::query()->findOrFail((int) $id));

        return (int) $id;
    }, $args),
    'action' => ['done' => app(ContainerManager::class)->action(Deployment::query()->findOrFail((int) $args[0]), $args[1])],
    'change' => change(),
    'dump' => dump_all(),
    default => exit(2),
};
echo json_encode($out, JSON_UNESCAPED_UNICODE | JSON_UNESCAPED_SLASHES | JSON_THROW_ON_ERROR), "\n";

function seed(string $url, string $fingerprint, string $pin, string $secret): array
{
    User::query()->create(['username' => 'beispiel', 'password' => 'beispiel-passwort-1']);
    foreach ([
        'vmid_min' => 200, 'vmid_max' => 899999, 'timezone' => 'Europe/Vienna', 'default_tags' => 'pk95proxapps;lab', 'apt_upgrade' => false,
        'destroy_on_failure' => true, 'authorized_keys' => 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleExampleExampleExampleExampleExampleExa beispiel@example.com',
        'auto_update_time' => '04:15', 'auto_rollback' => false, 'keep_snapshots' => 4,
    ] as $key => $value) {
        Settings::put($key, $value);
    }

    $real = Connection::query()->create(['name' => 'Prüfstand', 'url' => $url, 'token_id' => 'proxapps@pve!deploy', 'token_secret' => $secret,
        'tls_mode' => 'pin', 'fingerprint' => $fingerprint, 'pin' => $pin, 'pool' => 'lab']);
    Connection::query()->create(['name' => 'Zweites „Haus“', 'url' => 'https://127.0.0.1:9', 'token_id' => 'a@pve!b', 'token_secret' => 'geheim-äöü/\\"', 'tls_mode' => 'insecure']);
    NetworkProfile::query()->create(['name' => 'LAN', 'bridge' => 'vmbr0', 'cidr' => '192.0.2.0/24', 'gateway' => '192.0.2.1', 'dns' => '192.0.2.1',
        'pool_start' => '192.0.2.100', 'pool_end' => '192.0.2.120', 'is_default' => true]);
    NetworkProfile::query()->create(['name' => 'Gäste (VLAN 20)', 'bridge' => 'vmbr1', 'vlan' => 20, 'cidr' => '198.51.100.0/24', 'searchdomain' => 'gast.example.com',
        'vmid_pattern' => '{vlan}{o4:03}', 'firewall' => true]);

    $ids = [];
    $add = function (string $host, int $octet, array $more = []) use ($real, &$ids): Deployment {
        $ip = '192.0.2.'.$octet;
        $success = ($more['status'] ?? 'success') === 'success';
        $d = Deployment::query()->create($more + [
            'app_id' => 'adguard-home', 'app_name' => 'AdGuard Home', 'connection_id' => $real->id, 'node' => 'pve1', 'vmid' => 2000 + $octet, 'hostname' => $host,
            'ip' => $ip, 'status' => 'success', 'step' => 'done',
            'spec' => ['app_id' => 'adguard-home', 'node' => 'pve1', 'vmid' => 2000 + $octet, 'hostname' => $host, 'cores' => 1, 'memory' => 512, 'swap' => 512, 'disk' => 4,
                'rootfs_storage' => 'local-lvm', 'template_storage' => 'local', 'template' => '', 'profile_id' => 1,
                'net' => ['mode' => 'static', 'ip' => $ip, 'prefix' => 24, 'gateway' => '192.0.2.1', 'bridge' => 'vmbr0', 'vlan' => null, 'dns' => '192.0.2.1',
                    'searchdomain' => '', 'firewall' => false],
                'unprivileged' => true, 'nesting' => true, 'onboot' => true, 'tags' => 'pk95proxapps;lab', 'ssh_keys' => '', 'apt_upgrade' => true,
                'destroy_on_failure' => false, 'timezone' => 'Europe/Vienna', 'params' => ['ADMIN_USER' => 'ädmin', 'WEB_PORT' => '80']],
            'secrets' => ['root_password' => "root-{$host}-äöü", 'params' => ['ADMIN_PASS' => 'geheim/\\"'.$octet]],
            'result' => $success ? ['url' => "http://{$ip}:80/", 'user' => 'ädmin', 'password_param' => 'ADMIN_PASS', 'notes' => "Zeile 1\nZeile „2“", 'container_created' => true,
                'host_keys' => ['ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExample']] : null,
            'finished_at' => in_array($more['status'] ?? 'success', ['queued', 'running'], true) ? null : now()->subDay(),
        ]);
        DeploymentLogger::log($d, "Deployment von AdGuard Home als CT {$d->vmid} auf pve1 eingeplant.", 'info', 'validate');
        $ids[$host] = $d->id;

        return $d;
    };

    $add('adguard', 53, ['app_version' => 'v0.107.0', 'latest_version' => 'v0.108.0', 'os_updates' => 7, 'updates_checked_at' => now()->subHour()]);
    foreach (['weg-a', 'weg-b', 'weg-c', 'weg-d', 'weg-e', 'weg-f'] as $i => $host) {
        $add($host, 61 + $i);
    }
    $add('kaputt', 71, ['status' => 'failed', 'step' => 'verify', 'error' => 'Funktionsprüfung fehlgeschlagen: „http://192.0.2.71/“ antwortet nicht.']);
    $add('abgebrochen', 72, ['status' => 'cancelled', 'step' => 'packages', 'error' => 'Ausrollen wurde abgebrochen.', 'cancel_requested' => true]);
    $add('entfernt', 73, ['status' => 'removed', 'step' => 'removed', 'result' => ['container_removed' => true]]);
    $add('laeuft', 74, ['status' => 'running', 'step' => 'packages']); // interrupted by the update
    $waiting = $add('wartet', 75, ['status' => 'queued', 'step' => 'validate']);
    RunDeployment::dispatch($waiting->id)->delay(now()->addDay());
    $add('blieb', 78, ['result' => ['url' => 'http://192.0.2.78:80/', 'removal_error' => 'Löschen fehlgeschlagen: gesperrt', 'removal_step' => 'r_destroy'],
        'update_check_error' => 'SSH: Zeitüberschreitung']);

    $updated = $add('aktualisiert', 76, ['app_version' => 'v0.108.0']);
    $run = function (Deployment $d, string $status, array $more) {
        $r = UpdateRun::query()->create($more + ['deployment_id' => $d->id, 'status' => $status, 'trigger' => 'manual', 'started_at' => now()->subHours(3),
            'finished_at' => in_array($status, ['queued', 'running'], true) ? null : now()->subHours(2)]);
        DeploymentLogger::log($d, "Update {$status} – „äöü“", 'step', 'u_update', $r->id);

        return $r;
    };
    $run($updated, 'success', ['trigger' => 'schedule', 'step' => 'done', 'snapshot' => 'pk95proxapps_upd_1', 'snapshot_exists' => true, 'from_version' => 'v0.107.0',
        'to_version' => 'v0.108.0', 'os_packages' => 12]);
    $run($updated, 'rolled_back', ['step' => 'u_rollback', 'snapshot' => 'pk95proxapps_upd_2', 'snapshot_exists' => false, 'error' => 'Prüfung fehlgeschlagen']);
    $run($updated, 'failed', ['step' => 'u_snapshot', 'error' => 'Kein Platz für den Snapshot']);
    $run($updated, 'running', ['step' => 'u_update', 'snapshot' => 'pk95proxapps_upd_4', 'snapshot_exists' => true]); // interrupted by the update
    $later = $run($add('spaeter', 77), 'queued', ['step' => null, 'started_at' => null]);
    RunUpdate::dispatch($later->id)->delay(now()->addDay());

    DB::table('failed_jobs')->insert(['uuid' => '00000000-0000-4000-8000-000000000001', 'connection' => 'database', 'queue' => 'default', 'payload' => '{"displayName":"App\\\\Jobs\\\\CheckUpdates"}',
        'exception' => 'Beispiel: „äöü“', 'failed_at' => now()]);

    return ['cookie' => Auth::guard('web')->getRecallerName(), 'ids' => $ids];
}

function change(): array
{
    Settings::put('keep_snapshots', 6);
    NetworkProfile::query()->create(['name' => 'Wieder aus 1.7', 'bridge' => 'vmbr0', 'cidr' => '203.0.113.0/24']);

    return [];
}

function dump_all(): array
{
    $rows = fn (string $model) => $model::query()->orderBy('id')->get()->map(fn ($m) => $m->makeVisible($m->getHidden())->toArray())->all();

    return [
        'settings' => Settings::all(),
        'users' => $rows(User::class),
        'connections' => $rows(Connection::class),
        'profiles' => $rows(NetworkProfile::class),
        'deployments' => $rows(Deployment::class),
        'runs' => $rows(UpdateRun::class),
        'logs' => $rows(DeploymentLog::class),
        'passkeys' => DB::table('passkeys')->orderBy('id')->get()->map(fn ($r) => ['credential' => json_decode($r->credential, true)] + (array) $r)->all(),
        'jobs' => DB::table('jobs')->orderBy('id')->get()->map(function ($r) {
            $job = unserialize(json_decode($r->payload, true)['data']['command']);

            return ['id' => $r->id, 'kind' => class_basename($job), 'target' => $job->deploymentId ?? $job->updateRunId ?? null, 'running' => $r->reserved_at !== null];
        })->all(),
        'failed_jobs' => DB::table('failed_jobs')->orderBy('id')->get()->map(fn ($r) => (array) $r)->all(),
        'migrations' => DB::table('migrations')->orderBy('migration')->pluck('migration')->all(),
        'versions' => [Connection::query()->find(1)?->client()->version()['version'] ?? null],
    ];
}
