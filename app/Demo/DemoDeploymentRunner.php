<?php

namespace App\Demo;

use App\Models\Deployment;
use App\Services\Catalog\Catalog;
use App\Services\Deploy\DeployFormService;
use App\Services\Deploy\DeploymentLogger;
use App\Services\Deploy\DeploymentRunner;
use Illuminate\Support\Sleep;

/**
 * Deploying in the demo: walks through the same steps with a short pause each (so the progress
 * is visible), creates nothing and ends with a sample container in the list (DemoProxmox
 * shows every successful deployment as a running container).
 */
class DemoDeploymentRunner extends DeploymentRunner
{
    private const LINES = [
        'validate' => ['VMID {vmid} ist frei.', 'IP {ip} ist frei.'],
        'template' => ['Vorlage '.DemoProxmox::TEMPLATE.' liegt auf local.'],
        'create' => ['Container {vmid} ({hostname}) auf {node} angelegt.'],
        'start' => ['Container {vmid} gestartet.'],
        'network' => ['{ip} antwortet, SSH ist erreichbar.'],
        'base' => ['Debian-Pakete aktualisiert, Zeitzone gesetzt.'],
        'install' => ['{app} installiert.'],
        'verify' => ['Dienst antwortet.'],
    ];

    public function run(Deployment $d): void
    {
        $claimed = Deployment::query()->whereKey($d->id)->where('status', 'queued')
            ->update(['status' => 'running', 'updated_at' => now()]);
        if (! $claimed) {
            return;
        }
        $d->refresh();
        $app = app(Catalog::class)->get($d->app_id);
        $spec = (array) $d->spec;
        $context = ['ip' => (string) ($d->ip ?? ''), 'hostname' => $d->hostname, 'vmid' => $d->vmid] + (array) ($spec['params'] ?? []);
        $fill = fn (string $line) => strtr($line, ['{vmid}' => (string) $d->vmid, '{ip}' => $d->ip ?: 'DHCP', '{hostname}' => $d->hostname,
            '{node}' => $d->node, '{app}' => $d->app_name]);

        foreach (DeployFormService::STEPS as [$step, $label]) {
            if ($d->refresh()->cancel_requested) {
                $d->forceFill(['status' => 'cancelled', 'error' => 'Vom Benutzer abgebrochen.', 'finished_at' => now()])->save();
                DeploymentLogger::log($d, 'Ausrollen wurde abgebrochen.', 'error', $step);

                return;
            }
            $d->forceFill(['status' => 'running', 'step' => $step])->save();
            DeploymentLogger::log($d, '── '.$label, 'step', $step);
            foreach (self::LINES[$step] as $line) {
                DeploymentLogger::log($d, $fill($line), 'info', $step);
            }
            Sleep::for(700)->milliseconds();
        }

        DemoProxmox::setState($d->vmid, 'running');
        $access = $app?->access ?? [];
        $result = [
            'url' => ! empty($access['url']) ? Catalog::render((string) $access['url'], $context) : '',
            'user' => ! empty($access['user']) ? Catalog::render((string) $access['user'], $context) : '',
            'password_param' => $access['password_param'] ?? null,
            'notes' => $app ? Catalog::render($app->notes, $context) : '',
            'proxy_url' => '',
            'host_keys' => [],
        ];
        $d->forceFill(['status' => 'success', 'step' => 'done', 'finished_at' => now(),
            'result' => array_merge((array) ($d->result ?? []), $result)])->save();
        DeploymentLogger::log($d, "✔ {$d->app_name} ist bereit (Demo: Beispiel-Container, nichts wurde wirklich angelegt).", 'success', 'done');
    }
}
