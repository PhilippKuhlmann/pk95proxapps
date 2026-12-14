<?php

namespace App\Demo;

use App\Models\UpdateRun;
use App\Services\Deploy\DeploymentLogger;
use App\Services\Updates\UpdateRunner;
use Illuminate\Support\Sleep;

/**
 * Updates in the demo: the same steps with a short pause each, then the container counts as
 * current (app on the newest version, no Debian updates left). A rollback only marks the run.
 */
class DemoUpdateRunner extends UpdateRunner
{
    public function run(UpdateRun $run): void
    {
        $claimed = UpdateRun::query()->whereKey($run->id)->where('status', 'queued')
            ->update(['status' => 'running', 'started_at' => now(), 'updated_at' => now()]);
        $d = $run->deployment;
        if (! $claimed || ! $d) {
            return;
        }
        $run->refresh();
        $from = $d->app_version;
        $to = $d->latest_version ?: $d->app_version;
        $packages = (int) ($d->os_updates ?? 0);
        $snapshot = 'pk95proxapps_upd_'.now()->format('Ymd_His');
        $log = fn (string $message, string $level, string $step) => DeploymentLogger::log($d, $message, $level, $step, $run->id);

        $lines = [
            'u_check' => ["Container {$d->vmid} läuft."],
            'u_snapshot' => ["Snapshot {$snapshot} angelegt."],
            'u_os' => [$packages > 0 ? "{$packages} Debian-Pakete aktualisiert." : 'Debian-Pakete sind aktuell.'],
            'u_app' => [$from !== $to ? "{$d->app_name} {$from} → {$to}." : "{$d->app_name} ist aktuell."],
            'u_verify' => ['Dienst antwortet.'],
            'u_cleanup' => ['Ältere Snapshots aufgeräumt.'],
        ];
        $run->forceFill(['from_version' => $from, 'snapshot' => $snapshot, 'snapshot_exists' => true, 'os_packages' => $packages])->save();
        foreach (UpdateRun::STEPS as [$step, $label]) {
            $run->forceFill(['step' => $step])->save();
            $log('── '.$label, 'step', $step);
            foreach ($lines[$step] as $line) {
                $log($line, 'info', $step);
            }
            Sleep::for(600)->milliseconds();
        }

        $d->forceFill(['app_version' => $to, 'os_updates' => 0, 'updates_checked_at' => now(), 'update_check_error' => null])->save();
        $run->forceFill(['status' => 'success', 'step' => 'done', 'to_version' => $to, 'finished_at' => now()])->save();
        $log('✔ Update abgeschlossen'.($to ? " – {$d->app_name} {$to}" : '').' (Demo).', 'success', 'done');
    }

    public function rollback(UpdateRun $run): void
    {
        if (! $run->deployment) {
            return;
        }
        $run->forceFill(['status' => 'rolled_back'])->save();
        DeploymentLogger::log($run->deployment, "Manuell auf den Stand vor Update #{$run->id} zurückgerollt ({$run->snapshot}).",
            'success', 'u_rollback', $run->id);
    }
}
