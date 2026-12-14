<?php

namespace Database\Seeders;

use App\Demo\Demo;
use App\Demo\DemoProxmox;
use App\Models\Connection;
use App\Models\Deployment;
use App\Models\DeploymentLog;
use App\Models\NetworkProfile;
use App\Models\UpdateRun;
use App\Models\User;
use App\Services\Catalog\AppDefinition;
use App\Services\Catalog\Catalog;
use App\Services\Deploy\DeployFormService;
use App\Support\Settings;
use Illuminate\Database\Seeder;
use Illuminate\Support\Carbon;

/**
 * Sample installation for demo mode (PK95_DEMO=1), as in PK95 Core's demo of ProxApps: the demo
 * account, the cluster "Musterstadt" (DemoProxmox), two network profiles and the apps of Muster
 * GmbH as CT 201–205, a Stirling-PDF tried and removed again and an Immich that failed. Example
 * values only; times are relative to now, so the demo looks current whenever it starts.
 */
class DemoSeeder extends Seeder
{
    private const DAY = 86400;

    /** [id, app, hostname, vmid, node, last octet, status, step, created (s ago), duration (s), subdomain, versions [installed, latest, os]] */
    private const DEPLOYMENTS = [
        [1, 'nextcloud-aio', 'nextcloud', 201, 'pve1', 51, 'success', 'done', 45 * self::DAY + 19260, 734, 'cloud', ['11.6.0', '11.7.0', 12]],
        [2, 'vaultwarden', 'vault', 202, 'pve1', 52, 'success', 'done', 44 * self::DAY + 7620, 188, 'vault', ['1.35.2', '1.35.2', 0]],
        [3, 'forgejo', 'git', 203, 'pve2', 53, 'success', 'done', 38 * self::DAY + 23640, 241, 'git', ['13.0.2', '13.0.3', 3]],
        [4, 'bookstack', 'wiki', 204, 'pve2', 54, 'success', 'done', 31 * self::DAY + 11700, 392, 'wiki', ['v26.10.2', 'v26.10.2', 0]],
        [5, 'paperless-ngx', 'paperless', 205, 'pve2', 55, 'success', 'done', 26 * 3600 + 540, 506, 'paperless', ['2.21.4', '2.21.4', 0]],
        [6, 'stirling-pdf', 'pdf', 206, 'pve1', 56, 'removed', 'removed', 22 * 3600 + 1800, 297, 'pdf', null],
        [7, 'immich', 'fotos', 207, 'pve1', 57, 'failed', 'verify', 18 * 3600 + 720, 1023, 'fotos', null],
    ];

    /** [id, deployment, status, trigger, days ago, from, to, packages, error, snapshot kept] */
    private const UPDATE_RUNS = [
        [2, 1, 'success', 'schedule', 30, '11.4.1', '11.5.0', 18, null, false],
        [3, 4, 'success', 'schedule', 19, 'v26.10.1', 'v26.10.2', 6, null, false],
        [4, 2, 'success', 'schedule', 19, '1.35.0', '1.35.1', 11, null, false],
        [5, 1, 'rolled_back', 'schedule', 16, '11.5.0', '11.5.1', 14,
            'Funktionsprüfung fehlgeschlagen: https://192.0.2.51/ antwortet mit HTTP 503 (Wartungsmodus). Snapshot wiederhergestellt.', false],
        [6, 3, 'success', 'manual', 23, '13.0.1', '13.0.2', 9, null, true],
        [7, 1, 'success', 'manual', 9, '11.5.1', '11.6.0', 21, null, true],
        [8, 4, 'success', 'schedule', 2, 'v26.10.2', 'v26.10.2', 4, null, true],
        [9, 2, 'success', 'schedule', 2, '1.35.1', '1.35.2', 7, null, true],
    ];

    public function run(): void
    {
        User::query()->updateOrCreate(['username' => Demo::USERNAME], ['password' => Demo::PASSWORD]);
        Settings::put('timezone', 'Europe/Berlin');

        $created = now()->subSeconds(46 * self::DAY + 4 * 3600);
        $connection = Connection::query()->forceCreate([
            'name' => 'Proxmox-Cluster Musterstadt', 'url' => DemoProxmox::URL, 'token_id' => 'pk95proxapps@pve!pk95',
            'token_secret' => '00000000-0000-4000-8000-000000000000', 'tls_mode' => 'pin', 'pool' => 'pk95-apps',
            'fingerprint' => implode(':', str_split(strtoupper(hash('sha256', 'pk95proxapps-demo')), 2)),
            'pin' => 'sha256//'.base64_encode(hash('sha256', 'pk95proxapps-demo', true)),
            'created_at' => $created, 'updated_at' => $created,
        ]);
        NetworkProfile::query()->forceCreate(['name' => 'Server-LAN', 'bridge' => 'vmbr0', 'cidr' => '192.0.2.0/24', 'gateway' => '192.0.2.1',
            'dns' => '192.0.2.5', 'searchdomain' => 'example.com', 'pool_start' => '192.0.2.50', 'pool_end' => '192.0.2.99',
            'is_default' => true, 'created_at' => $created, 'updated_at' => $created]);
        NetworkProfile::query()->forceCreate(['name' => 'DMZ (VLAN 20)', 'bridge' => 'vmbr0', 'vlan' => 20, 'cidr' => '198.51.100.0/24',
            'gateway' => '198.51.100.1', 'dns' => '192.0.2.5', 'searchdomain' => 'example.com', 'pool_start' => '198.51.100.10',
            'pool_end' => '198.51.100.49', 'vmid_pattern' => '{o3}{o4:03}', 'firewall' => true, 'created_at' => $created, 'updated_at' => $created]);

        $catalog = app(Catalog::class);
        foreach (self::DEPLOYMENTS as [$id, $appId, $host, $vmid, $node, $octet, $status, $step, $ago, $duration, $sub, $versions]) {
            $app = $catalog->get($appId);
            if ($app === null) {
                continue;
            }
            $ip = '192.0.2.'.$octet;
            [$spec, $secrets] = $this->spec($app, $host, $vmid, $node, $ip, $sub);
            $started = now()->subSeconds($ago);
            $finished = $status === 'removed' ? now()->subSeconds(5 * 3600 + 610) : $started->copy()->addSeconds($duration);
            [$installed, $latest, $os] = $versions ?? [null, null, null];
            $d = Deployment::query()->forceCreate([
                'id' => $id, 'app_id' => $appId, 'app_name' => $app->name, 'connection_id' => $connection->id, 'node' => $node,
                'vmid' => $vmid, 'hostname' => $host, 'ip' => $ip, 'status' => $status, 'step' => $step,
                'spec' => $spec, 'secrets' => $secrets, 'result' => $this->result($app, $status, $ip, $spec),
                'error' => $status === 'failed' ? "Funktionsprüfung fehlgeschlagen: http://{$ip}:2283/ antwortet nach 600 s nicht (Verbindung abgelehnt). "
                    .'Immich braucht für die Gesichtserkennung mindestens 6144 MB RAM – der Container hatte 4096 MB.' : null,
                'finished_at' => $finished, 'created_at' => $started, 'updated_at' => $finished,
                'app_version' => $installed, 'latest_version' => $latest, 'os_updates' => $os,
                'updates_checked_at' => $versions === null ? null : now()->subSeconds(2 * 3600 + 1140 + $id * 37),
            ]);
            $this->deployLog($d, $started, $duration);
        }

        foreach (self::UPDATE_RUNS as [$id, $deploymentId, $status, $trigger, $days, $from, $to, $packages, $error, $kept]) {
            $started = Carbon::now('Europe/Berlin')->subDays($days)->setTime($trigger === 'schedule' ? 3 : 17, $trigger === 'schedule' ? 30 : 12, 4 + $id)->utc();
            UpdateRun::query()->forceCreate([
                'id' => $id, 'deployment_id' => $deploymentId, 'status' => $status, 'trigger' => $trigger,
                'step' => $status === 'success' ? 'done' : 'u_rollback', 'snapshot' => 'pk95proxapps_upd_'.$started->format('Ymd_His'),
                'snapshot_exists' => $kept, 'from_version' => $from, 'to_version' => $to, 'os_packages' => $packages, 'error' => $error,
                'started_at' => $started, 'finished_at' => $started->copy()->addSeconds(180 + $packages * 9),
                'created_at' => $started, 'updated_at' => $started->copy()->addSeconds(180 + $packages * 9),
            ]);
        }
    }

    /**
     * Spec and secrets as the deploy form would store them.
     *
     * @return array{0: array<string, mixed>, 1: array{root_password: string, params: array<string, string>}}
     */
    private function spec(AppDefinition $app, string $host, int $vmid, string $node, string $ip, string $sub): array
    {
        $params = [];
        $secrets = [];
        foreach ($app->parameters as $p) {
            $key = (string) $p['key'];
            if (($p['type'] ?? '') === 'password') {
                $secrets[$key] = self::password($host.$key);

                continue;
            }
            $params[$key] = in_array($key, ['ROOT_URL', 'APP_URL', 'DOMAIN', 'PUBLIC_URL'], true)
                ? 'https://'.$sub.'.example.com'
                : ($p['default'] ?? '');
        }
        $spec = [
            'app_id' => $app->id, 'node' => $node, 'vmid' => $vmid, 'hostname' => $host,
            'cores' => (int) ($app->resources['cores'] ?? 2), 'memory' => (int) ($app->resources['memory'] ?? 2048),
            'swap' => (int) ($app->resources['swap'] ?? 512), 'disk' => (int) ($app->resources['disk'] ?? 8),
            'rootfs_storage' => 'local-zfs', 'template_storage' => 'local', 'template' => 'local:vztmpl/'.DemoProxmox::TEMPLATE,
            'profile_id' => 1,
            'net' => ['mode' => 'static', 'ip' => $ip, 'prefix' => 24, 'gateway' => '192.0.2.1', 'bridge' => 'vmbr0', 'vlan' => null,
                'dns' => '192.0.2.5', 'searchdomain' => 'example.com', 'firewall' => false],
            'unprivileged' => true, 'nesting' => true, 'onboot' => true, 'tags' => 'pk95proxapps', 'ssh_keys' => '',
            'apt_upgrade' => true, 'destroy_on_failure' => true, 'timezone' => 'Europe/Berlin', 'pool' => 'pk95-apps',
            'params' => $params, 'subdomain' => $sub, 'proxy' => (bool) $app->proxy, 'domain' => $sub.'.example.com',
        ];

        return [$spec, ['root_password' => '', 'params' => $secrets]];
    }

    /**
     * @param  array<string, mixed>  $spec
     * @return array<string, mixed>
     */
    private function result(AppDefinition $app, string $status, string $ip, array $spec): array
    {
        $context = ['ip' => $ip, 'hostname' => $spec['hostname'], 'vmid' => $spec['vmid']] + $spec['params'];
        $url = ! empty($app->access['url']) ? Catalog::render((string) $app->access['url'], $context) : '';
        if (str_contains($url, '{')) {
            $url = 'https://'.$spec['domain'].'/';
        }

        return match ($status) {
            'success' => ['url' => $url, 'user' => ! empty($app->access['user']) ? Catalog::render((string) $app->access['user'], $context) : '',
                'password_param' => $app->access['password_param'] ?? null, 'notes' => Catalog::render($app->notes, $context),
                'proxy_url' => '', 'host_keys' => []],
            'removed' => ['url' => $url, 'container_removed' => true],
            default => ['container_removed' => true],
        };
    }

    private function deployLog(Deployment $d, Carbon $started, int $duration): void
    {
        $steps = DeployFormService::STEPS;
        $last = array_search($d->step, array_column($steps, 0), true);
        $count = $last === false ? count($steps) : $last + 1;
        $rows = [['info', 'validate', "Deployment von {$d->app_name} als CT {$d->vmid} auf {$d->node} eingeplant."]];
        foreach (array_slice($steps, 0, $count) as [$step, $label]) {
            $rows[] = ['step', $step, '── '.$label];
        }
        $rows[] = $d->status === 'failed'
            ? ['error', 'verify', '✖ '.$d->error]
            : ['success', 'done', "✔ {$d->app_name} ist bereit: ".(((array) $d->result)['url'] ?? $d->ip)];
        if ($d->status === 'removed') {
            $rows[] = ['info', 'r_destroy', "Container {$d->vmid} gelöscht."];
        }
        foreach ($rows as $i => [$level, $step, $message]) {
            DeploymentLog::query()->insert(['deployment_id' => $d->id, 'level' => $level, 'step' => $step, 'message' => $message,
                'created_at' => $started->copy()->addSeconds((int) ($duration * $i / count($rows)))]);
        }
    }

    /** A made-up password, stable per deployment and parameter. */
    private static function password(string $seed): string
    {
        $chars = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789';
        $hash = hash('sha256', 'pk95proxapps-demo-'.$seed, true);
        $out = '';
        for ($i = 0; $i < 20; $i++) {
            $out .= $chars[ord($hash[$i]) % strlen($chars)];
        }

        return implode('-', str_split($out, 5));
    }
}
