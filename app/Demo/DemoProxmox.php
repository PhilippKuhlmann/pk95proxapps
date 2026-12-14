<?php

namespace App\Demo;

use App\Models\Deployment;
use App\Models\UpdateRun;
use App\Services\Deploy\ContainerManager;
use GuzzleHttp\Promise\PromiseInterface;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\Http;

/**
 * The Proxmox VE API of the demo: a cluster "Musterstadt" with the nodes pve1 and pve2, a few
 * guests of other people and one container per ProxApps deployment (from the database, so new
 * demo deployments show up). Start, stop and remove change a state in the cache; every task
 * finishes at once with "OK". Values as in PK95 Core's demo (Muster GmbH, LAN 192.168.10.0/24).
 */
class DemoProxmox
{
    public const URL = 'https://192.168.10.2:8006';

    public const TEMPLATE = 'debian-13-standard_13.1-2_amd64.tar.zst';

    private const GIB = 1024 ** 3;

    /** Guests ProxApps did not create: [vmid, name, type, node, status, ip] */
    private const FOREIGN = [
        [100, 'srv-dc01', 'lxc', 'pve1', 'running', '192.168.10.10'],
        [101, 'srv-file01', 'lxc', 'pve1', 'running', '192.168.10.12'],
        [102, 'pk95', 'lxc', 'pve1', 'running', '192.168.10.5'],
        [110, 'backup', 'lxc', 'pve2', 'running', '192.168.10.21'],
        [111, 'homeassistant', 'qemu', 'pve2', 'running', '192.168.10.60'],
        [112, 'win-test', 'qemu', 'pve2', 'stopped', '192.168.10.30'],
        [113, 'monitoring', 'lxc', 'pve2', 'running', '192.168.10.31'],
        [9000, 'debian-13-vorlage', 'qemu', 'pve1', 'stopped', null],
    ];

    public function respond(Request $request, string $path): PromiseInterface
    {
        $method = $request->method();
        parse_str((string) parse_url($request->url(), PHP_URL_QUERY), $query);
        $p = explode('/', trim($path, '/'));

        $data = match (true) {
            $path === '/version' => ['version' => '9.1.2', 'release' => '9.1', 'repoid' => '0c2d5a1b'],
            $path === '/nodes' => $this->nodes(),
            $path === '/cluster/status' => $this->clusterStatus(),
            $path === '/cluster/resources' => $this->resources(),
            $path === '/cluster/nextid' => $this->nextId($query),
            ($p[0] ?? '') === 'nodes' && isset($p[2]) => $this->node((string) $p[1], array_slice($p, 2), $method, $query),
            default => null,
        };
        if ($data instanceof PromiseInterface) {
            return $data;
        }
        if ($data === null) {
            return self::error(501, 'Im Demo-Modus nicht verfügbar.');
        }

        return Http::response(['data' => $data]);
    }

    /** @return list<array<string, mixed>> */
    private function nodes(): array
    {
        return [
            ['node' => 'pve1', 'status' => 'online', 'type' => 'node', 'id' => 'node/pve1', 'cpu' => 0.14, 'maxcpu' => 16,
                'mem' => (int) (64 * self::GIB * 0.46), 'maxmem' => 64 * self::GIB, 'disk' => 24 * self::GIB, 'maxdisk' => 94 * self::GIB,
                'uptime' => 38 * 86400 + 7211, 'level' => ''],
            ['node' => 'pve2', 'status' => 'online', 'type' => 'node', 'id' => 'node/pve2', 'cpu' => 0.09, 'maxcpu' => 12,
                'mem' => (int) (48 * self::GIB * 0.41), 'maxmem' => 48 * self::GIB, 'disk' => 19 * self::GIB, 'maxdisk' => 94 * self::GIB,
                'uptime' => 38 * 86400 + 6544, 'level' => ''],
        ];
    }

    /** @return list<array<string, mixed>> */
    private function clusterStatus(): array
    {
        return [
            ['type' => 'cluster', 'id' => 'cluster', 'name' => 'musterstadt', 'nodes' => 2, 'quorate' => 1, 'version' => 4],
            ['type' => 'node', 'id' => 'node/pve1', 'name' => 'pve1', 'nodeid' => 1, 'online' => 1, 'local' => 1, 'ip' => '192.168.10.3'],
            ['type' => 'node', 'id' => 'node/pve2', 'name' => 'pve2', 'nodeid' => 2, 'online' => 1, 'local' => 0, 'ip' => '192.168.10.4'],
        ];
    }

    /**
     * Every guest: vmid → name, type, node, ip and the ProxApps deployment (null for others).
     *
     * @return array<int, array{name: string, type: string, node: string, ip: ?string, deployment: ?Deployment}>
     */
    private function guests(): array
    {
        $guests = [];
        foreach (self::FOREIGN as [$vmid, $name, $type, $node, , $ip]) {
            $guests[$vmid] = ['name' => $name, 'type' => $type, 'node' => $node, 'ip' => $ip, 'deployment' => null];
        }
        $deployments = Deployment::query()->whereIn('status', ['success', 'removing'])->orderBy('id')->get();
        foreach ($deployments as $d) {
            if (self::state($d->vmid) !== 'destroyed') {
                $guests[$d->vmid] = ['name' => $d->hostname, 'type' => 'lxc', 'node' => $d->node, 'ip' => $d->ip, 'deployment' => $d];
            }
        }
        ksort($guests);

        return $guests;
    }

    /** @return list<array<string, mixed>> */
    private function resources(): array
    {
        $out = [];
        foreach ($this->guests() as $vmid => $g) {
            $out[] = ['id' => "{$g['type']}/{$vmid}", 'vmid' => $vmid, 'type' => $g['type'], 'node' => $g['node'], 'name' => $g['name'],
                'status' => $this->status($vmid), 'template' => $vmid === 9000 ? 1 : 0, 'maxmem' => 2 * self::GIB, 'maxcpu' => 2];
        }

        return $out;
    }

    /** @param  array<string, mixed>  $query */
    private function nextId(array $query): PromiseInterface|int
    {
        $used = array_keys($this->guests());
        if (isset($query['vmid'])) {
            return in_array((int) $query['vmid'], $used, true)
                ? self::error(400, "VM {$query['vmid']} already exists")
                : (int) $query['vmid'];
        }
        $id = 200;
        while (in_array($id, $used, true)) {
            $id++;
        }

        return $id;
    }

    /**
     * /nodes/{node}/…
     *
     * @param  list<string>  $p  path below the node
     * @param  array<string, mixed>  $query
     */
    private function node(string $node, array $p, string $method, array $query): mixed
    {
        $template = ['volid' => 'local:vztmpl/'.self::TEMPLATE, 'size' => 131_498_342, 'content' => 'vztmpl', 'format' => 'tzst'];

        return match (true) {
            $p === ['storage'] => ($query['content'] ?? '') === 'vztmpl'
                ? [['storage' => 'local', 'type' => 'dir', 'active' => 1, 'avail' => 71 * self::GIB, 'total' => 94 * self::GIB],
                    ['storage' => 'nas01-pve', 'type' => 'nfs', 'active' => 1, 'avail' => 2210 * self::GIB, 'total' => 3600 * self::GIB]]
                : [['storage' => 'local-zfs', 'type' => 'zfspool', 'active' => 1, 'avail' => 612 * self::GIB, 'total' => 860 * self::GIB],
                    ['storage' => 'nvme-thin', 'type' => 'lvmthin', 'active' => 1, 'avail' => 1340 * self::GIB, 'total' => 1800 * self::GIB]],
            $p === ['network'] => [
                ['iface' => 'vmbr0', 'type' => 'bridge', 'comments' => 'LAN 192.168.10.0/24', 'cidr' => '192.168.10.3/24', 'bridge_vlan_aware' => 1],
                ['iface' => 'vmbr1', 'type' => 'bridge', 'comments' => 'Storage (10 GbE)', 'cidr' => null, 'bridge_vlan_aware' => 0],
            ],
            count($p) === 3 && $p[0] === 'storage' && $p[2] === 'content' => [['volid' => $p[1].':vztmpl/'.self::TEMPLATE] + $template],
            $p === ['aplinfo'] => $method === 'POST'
                ? $this->task($node, 'download', '')
                : [['template' => 'debian-13-standard_13.2-1_amd64.tar.zst', 'os' => 'debian-13', 'section' => 'system', 'version' => '13.2-1', 'package' => 'debian-13-standard']],
            $p === ['lxc'] && $method === 'POST' => $this->task($node, 'vzcreate', ''),
            ($p[0] ?? '') === 'tasks' => ($p[2] ?? '') === 'log'
                ? [['n' => 1, 't' => 'TASK OK']]
                : ['status' => 'stopped', 'exitstatus' => 'OK', 'upid' => $p[1] ?? '', 'node' => $node],
            in_array($p[0] ?? '', ['lxc', 'qemu'], true) && isset($p[1]) => $this->guest($node, (int) $p[1], array_slice($p, 2), $method),
            default => null,
        };
    }

    /** @param  list<string>  $p  path below /nodes/{node}/lxc/{vmid} */
    private function guest(string $node, int $vmid, array $p, string $method): mixed
    {
        $g = $this->guests()[$vmid] ?? null;
        if ($g === null) {
            return self::error(500, "Configuration file 'nodes/{$node}/lxc/{$vmid}.conf' does not exist");
        }
        $d = $g['deployment'];

        return match (true) {
            $p === [] && $method === 'DELETE' => $this->change($vmid, 'destroyed', $node, 'vzdestroy'),
            $p === ['config'] && $method === 'PUT' => $d === null ? self::error(403, 'Permission check failed') : [],
            $p === ['config'] => $this->config($vmid, $g),
            $p === ['status', 'current'] => $this->current($vmid, $g),
            $p === ['interfaces'] => [['name' => 'lo', 'inet' => '127.0.0.1/8'], ['name' => 'eth0', 'inet' => ($g['ip'] ?? '192.168.10.99').'/24']],
            ($p[0] ?? '') === 'status' && $method === 'POST' => match ($p[1] ?? '') {
                'start', 'reboot' => $this->change($vmid, 'running', $node, 'vz'.$p[1]),
                'stop', 'shutdown' => $this->change($vmid, 'stopped', $node, 'vz'.$p[1]),
                default => null,
            },
            $p === ['snapshot'] && $method === 'GET' => $this->snapshots($d),
            ($p[0] ?? '') === 'snapshot' => $this->task($node, 'vzsnapshot', (string) $vmid),
            default => null,
        };
    }

    /**
     * @param  array{name: string, type: string, node: string, ip: ?string, deployment: ?Deployment}  $g
     * @return array<string, mixed>
     */
    private function config(int $vmid, array $g): array
    {
        $d = $g['deployment'];
        $spec = (array) ($d?->spec ?? []);
        $mac = strtoupper(implode(':', str_split(substr(md5((string) $vmid), 0, 6), 2)));
        $cfg = [
            'hostname' => $g['name'], 'arch' => 'amd64', 'ostype' => 'debian',
            'cores' => (int) ($spec['cores'] ?? 2), 'memory' => (int) ($spec['memory'] ?? 2048), 'swap' => (int) ($spec['swap'] ?? 512),
            'rootfs' => 'local-zfs:subvol-'.$vmid.'-disk-0,size='.((int) ($spec['disk'] ?? 8)).'G',
            'net0' => 'name=eth0,bridge=vmbr0,firewall=0,hwaddr=BC:24:11:'.$mac
                .',ip='.($g['ip'] !== null ? $g['ip'].'/24' : 'dhcp').',gw=192.168.10.1,type=veth',
            'unprivileged' => 1, 'onboot' => 1,
        ];
        if ($d !== null) {
            $cfg['tags'] = implode(';', [ContainerManager::TAG, ContainerManager::deploymentTag($d)]);
            $cfg['description'] = rawurlencode('Ausgerollt mit PK95 ProxApps (Deployment #'.$d->id.') am '
                .$d->created_at?->format('d.m.Y H:i').' UTC.');
            $cfg['features'] = 'nesting=1';
        } elseif ($g['type'] === 'qemu') {
            unset($cfg['hostname'], $cfg['rootfs'], $cfg['unprivileged']);
            $cfg['name'] = $g['name'];
        }

        return $cfg;
    }

    /**
     * @param  array{name: string, type: string, node: string, ip: ?string, deployment: ?Deployment}  $g
     * @return array<string, mixed>
     */
    private function current(int $vmid, array $g): array
    {
        $running = $this->status($vmid) === 'running';
        $memory = (int) (((array) ($g['deployment']?->spec ?? []))['memory'] ?? 2048) * 1024 * 1024;

        return ['vmid' => $vmid, 'name' => $g['name'], 'status' => $running ? 'running' : 'stopped',
            'uptime' => $running ? 3 * 86400 + $vmid * 97 : 0, 'cpu' => $running ? 0.01 + ($vmid % 7) / 100 : 0, 'cpus' => 2,
            'mem' => $running ? (int) ($memory * (0.18 + ($vmid % 5) / 20)) : 0, 'maxmem' => $memory];
    }

    /** @return list<array<string, mixed>> snapshots of a ProxApps container: those its update runs kept */
    private function snapshots(?Deployment $d): array
    {
        $out = [['name' => 'current', 'description' => 'You are here!', 'running' => 1]];
        if ($d === null) {
            return $out;
        }
        $runs = UpdateRun::query()->where('deployment_id', $d->id)->where('snapshot_exists', true)->whereNotNull('snapshot')->get();
        foreach ($runs as $run) {
            $out[] = ['name' => $run->snapshot, 'description' => 'PK95 ProxApps: vor Update #'.$run->id,
                'snaptime' => $run->started_at?->getTimestamp()];
        }

        return $out;
    }

    private function status(int $vmid): string
    {
        foreach (self::FOREIGN as [$id, , , , $status]) {
            if ($id === $vmid) {
                return self::state($vmid, $status);
            }
        }

        return self::state($vmid);
    }

    public static function state(int $vmid, string $default = 'running'): string
    {
        return (string) Cache::get("demo-ct:{$vmid}", $default);
    }

    public static function setState(int $vmid, string $state): void
    {
        Cache::forever("demo-ct:{$vmid}", $state);
    }

    private function change(int $vmid, string $state, string $node, string $type): string
    {
        self::setState($vmid, $state);

        return $this->task($node, $type, (string) $vmid);
    }

    private function task(string $node, string $type, string $id): string
    {
        $start = strtoupper(dechex(time()));

        return "UPID:{$node}:000".strtoupper(dechex(random_int(0x10000, 0xFFFFF))).":0{$start}:{$start}:{$type}:{$id}:pk95proxapps@pve!pk95:";
    }

    private static function error(int $status, string $message): PromiseInterface
    {
        return Http::response(['data' => null, 'message' => $message."\n"], $status);
    }
}
