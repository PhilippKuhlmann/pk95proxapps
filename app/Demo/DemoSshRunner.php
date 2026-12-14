<?php

namespace App\Demo;

use App\Services\Ssh\SshException;
use App\Services\Ssh\SshRunner;
use phpseclib3\Net\SSH2;

/**
 * SSH in the demo: never. The demo runners do not need it; anything else that tries fails
 * with a message instead of reaching a host.
 */
class DemoSshRunner extends SshRunner
{
    public function connect(string $host, int $timeout = 240, ?callable $onWait = null, ?callable $shouldCancel = null,
        array $hostKeys = []): SSH2
    {
        throw new SshException('Im Demo-Modus nicht verfügbar.');
    }
}
