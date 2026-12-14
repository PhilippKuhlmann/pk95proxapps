<section class="my-3 w-full rounded-xl border border-gray-200 bg-white p-5 shadow-xs sm:p-6 dark:border-gray-700 dark:bg-gray-800"
    x-data="passkeyVerwaltung({{ Js::from([
        'origin' => $origin,
        'optionsUrl' => route('passkey.registration-options', absolute: false),
        'storeUrl' => route('passkey.store', absolute: false),
        'confirmUrl' => route('profile.confirm', absolute: false),
    ]) }})" data-passkeys>
    <h2 class="font-CoconPro text-2xl text-cerulean-950 dark:text-cerulean-500">Passkeys</h2>
    <p class="mt-1 max-w-2xl text-sm text-gray-600 dark:text-gray-300">
        Melde dich mit Fingerabdruck, Gesicht oder Geräte-PIN an statt mit dem Passwort. Das Passwort bleibt als Ersatz gültig.
    </p>

    @if ($passkeys->isNotEmpty())
        <ul class="mt-4 divide-y divide-gray-100 rounded-lg border border-gray-200 dark:divide-gray-700 dark:border-gray-700">
            @foreach ($passkeys as $passkey)
                <li class="flex items-center gap-3 px-4 py-3" wire:key="passkey-{{ $passkey->id }}" data-passkey="{{ $passkey->id }}">
                    <x-icon name="key" class="h-5 w-5 shrink-0 text-gray-400" sw="1.5" />
                    <div class="min-w-0 flex-1">
                        <div class="truncate text-sm font-medium text-gray-900 dark:text-gray-100">{{ $passkey->name }}</div>
                        <div class="text-xs text-gray-500 dark:text-gray-400">
                            @if ($passkey->authenticator){{ $passkey->authenticator }} · @endif
                            angelegt {{ \App\Http\Support\Format::dt($passkey->created_at) }} ·
                            {{ $passkey->last_used_at ? 'zuletzt benutzt '.\App\Http\Support\Format::dt($passkey->last_used_at) : 'noch nicht benutzt' }}
                        </div>
                    </div>
                    <x-input.button type="button" size="sm" color="gray" x-bind:disabled="busy" aria-label="Passkey {{ $passkey->name }} entfernen"
                        x-on:click="$store.confirm.ask({ title: 'Passkey entfernen?', text: {{ Js::from('Mit „'.$passkey->name.'“ kannst du dich danach nicht mehr anmelden. Den Eintrag auf deinem Gerät löschst du dort selbst.') }}, button: 'Entfernen', ok: () => entfernen({{ Js::from(route('passkey.destroy', $passkey->id, absolute: false)) }}) })">
                        <x-icon name="trash" class="h-4 w-4" sw="1.5" />
                    </x-input.button>
                </li>
            @endforeach
        </ul>
    @endif

    @if ($demo)
        <p class="mt-4 rounded-lg border border-amber-300 bg-amber-50 px-3 py-2 text-sm text-amber-950 dark:border-amber-800 dark:bg-amber-900/20 dark:text-amber-100" data-passkey-hint>
            Passkeys sind in der Demo abgeschaltet.
        </p>
    @else
    <div wire:ignore>
        <p x-show="!bereit" x-cloak class="mt-4 rounded-lg border border-amber-300 bg-amber-50 px-3 py-2 text-sm text-amber-950 dark:border-amber-800 dark:bg-amber-900/20 dark:text-amber-100"
            data-passkey-hint x-text="grund"></p>

        <form x-show="bereit && !passwortNoetig" x-cloak class="mt-4 flex flex-wrap items-end gap-3" x-on:submit.prevent="hinzufuegen()">
            <div class="flex min-w-0 flex-1 flex-col sm:max-w-sm">
                <x-input.label for="passkey-name" value="Name" />
                <x-input.text id="passkey-name" type="text" x-model="name" maxlength="60" required placeholder="z. B. MacBook" autocomplete="off" class="mt-1 w-full" />
            </div>
            <x-input.button size="feld" x-bind:disabled="busy">Passkey hinzufügen</x-input.button>
        </form>

        <form x-show="passwortNoetig" x-cloak class="mt-4 rounded-lg border border-gray-200 p-4 dark:border-gray-700" x-on:submit.prevent="bestaetigen()" data-passkey-confirm>
            <x-input.label for="passkey-password" value="Zur Sicherheit: aktuelles Passwort" />
            <div class="mt-1 flex flex-wrap items-center gap-3">
                <x-input.text id="passkey-password" type="password" x-ref="passwort" x-model="passwort" autocomplete="current-password" class="min-w-40 flex-1 sm:max-w-sm" />
                <x-input.button size="feld" x-bind:disabled="busy">Bestätigen</x-input.button>
                <x-input.button type="button" size="feld" color="gray" x-on:click="abbrechen()">Abbrechen</x-input.button>
            </div>
        </form>

        <p x-show="fehler" x-cloak x-text="fehler" role="alert" class="mt-3 text-sm text-red-600 dark:text-red-400" data-passkey-error></p>
    </div>
    @endif
</section>
