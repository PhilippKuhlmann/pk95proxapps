<?php

namespace App\Demo;

use Attribute;

/**
 * Marks a Livewire action or updating/updated hook that also runs in demo mode. Everything without
 * this marker is refused there (DemoReadOnly), so only mark what stores, changes and deletes
 * nothing. $why says why it is harmless.
 */
#[Attribute(Attribute::TARGET_METHOD)]
final class DemoAllowed
{
    public function __construct(public string $why) {}
}
