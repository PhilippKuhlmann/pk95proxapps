<?php

namespace App\Demo;

use App\Models\Deployment;
use App\Services\Updates\UpdateChecker;

/**
 * Checking for updates in the demo: no SSH and no release lookup, the versions of the sample
 * data stay as they are, only the time of the check moves.
 */
class DemoUpdateChecker extends UpdateChecker
{
    public function check(Deployment $d): void
    {
        $d->forceFill(['updates_checked_at' => now(), 'update_check_error' => null])->save();
    }
}
