<?php

return [

    // Environment variables are named PK95PROXAPPS_*; installations from before 1.3 that still
    // set PROXAPPS_* keep working, those names are read as a fallback.

    // Release version: the Docker image sets PK95PROXAPPS_VERSION from the git tag (v1.2.3 → 1.2.3).
    'version' => env('PK95PROXAPPS_VERSION', env('PROXAPPS_VERSION', '1.0.0')),

    /*
    | PK95 Core mode (app protocol v1): PK95 Core starts this instance as a container and
    | sets these variables. The own web interface is then off; Core uses /api/bridge.
    */
    'core' => [
        'enabled' => in_array(env('PK95_CORE_MODE'), ['1', 1, true], true),
        'url' => env('PK95_CORE_URL', ''),
        'token' => env('PK95_CORE_TOKEN', ''),
    ],

    /*
    | Demo mode (PK95_DEMO=1; 1, true, yes and on count): Proxmox, SSH and every other outside
    | contact are answered inside the app with sample data (App\Demo). The image starts with a
    | fresh database outside the data volume. Ignored under PK95 Core. Never set in production.
    */
    'demo' => filter_var(env('PK95_DEMO', false), FILTER_VALIDATE_BOOL)
        && ! in_array(env('PK95_CORE_MODE'), ['1', 1, true], true),

    /*
    | Directory holding the app catalog (catalog/<id>/app.yaml + install script).
    */
    'catalog_dir' => env('PK95PROXAPPS_CATALOG', env('PROXAPPS_CATALOG', base_path('catalog'))),

    /*
    | Base provisioning script that runs in every new container before the app installer.
    */
    'base_script' => env('PK95PROXAPPS_BASE_SCRIPT', env('PROXAPPS_BASE_SCRIPT', resource_path('provisioning/base.sh'))),

    /*
    | Private key of the deployer SSH key pair (ed25519, created on first use).
    */
    'ssh_key_path' => env('PK95PROXAPPS_SSH_KEY', env('PROXAPPS_SSH_KEY', storage_path('app/private/ssh/id_ed25519'))),

    /*
    | Seconds between Proxmox task status polls and between retries (SSH, DHCP, health check).
    */
    'poll_interval' => (float) env('PK95PROXAPPS_POLL_INTERVAL', env('PROXAPPS_POLL_INTERVAL', 1.5)),
    'retry_interval' => (float) env('PK95PROXAPPS_RETRY_INTERVAL', env('PROXAPPS_RETRY_INTERVAL', 3)),

    /*
    | Upper limit (seconds) for one whole deployment run. Null = job timeout minus 5 minutes
    | (RunDeployment::TIMEOUT − 300); larger values are capped to that.
    */
    'deploy_budget' => env('PK95PROXAPPS_DEPLOY_BUDGET', env('PROXAPPS_DEPLOY_BUDGET')),

    /*
    | How long the list of used IP addresses per connection is cached.
    */
    'used_ips_cache_seconds' => 20,

    /*
    | Defaults for the settings stored in the "settings" table.
    */
    'defaults' => [
        // Applies when a network profile has no own pattern: IP 198.51.100.55 → VMID 100055.
        'vmid_pattern' => '{o3}{o4:03}',
        // Central updates
        'auto_update_enabled' => false,
        'auto_update_time' => '03:00',
        'auto_update_last_run' => '',
        'snapshot_before_update' => true,
        'auto_rollback' => true,
        'keep_snapshots' => 3,
        'vmid_min' => 100,
        'vmid_max' => 999999,
        'default_tags' => 'pk95proxapps',
        'timezone' => 'Europe/Berlin',
        'apt_upgrade' => true,
        'destroy_on_failure' => false,
        'authorized_keys' => '',
    ],
];
