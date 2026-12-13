<?php

namespace App\Livewire\Profile;

use Illuminate\View\View;
use Livewire\Component;

/**
 * Passkeys of the signed-in user. The list comes from here; adding and removing runs in the browser
 * (resources/js/passkeys.js) against the routes of laravel/passkeys, which ask for the password first.
 */
class Passkeys extends Component
{
    public function render(): View
    {
        return view('livewire.profile.passkeys', [
            'passkeys' => auth()->user()->passkeys()->latest('id')->get(),
            'origin' => config('passkeys.allowed_origins')[0],
        ]);
    }
}
