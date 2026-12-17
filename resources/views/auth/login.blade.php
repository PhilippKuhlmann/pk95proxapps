<x-layouts::guest title="Anmeldung">
    <x-anmeldeblatt kopf="Anmeldung" bild="ui/plans/proxapps">

        <form method="POST" action="{{ route('login.store') }}">
            @csrf

            <x-input.fehler feld="username" art="banner" />

            @if (config('pk95proxapps.demo'))
                <p class="mb-5 rounded-md bg-cerulean-50 px-3 py-2 text-sm text-cerulean-800 dark:bg-cerulean-950 dark:text-cerulean-200" data-demo-login>
                    Demo-Modus: Benutzer <strong>{{ \App\Demo\Demo::USERNAME }}</strong>,
                    Passwort <strong>{{ \App\Demo\Demo::PASSWORD }}</strong>
                </p>
            @endif

            <div>
                <x-input.feldname for="username" value="Benutzername" />
                <x-input.text id="username" feld="username" class="mt-1.5 block w-full" type="text"
                    name="username" :value="old('username')" autocomplete="username" required autofocus />
            </div>

            <div class="mt-5">
                <x-input.feldname for="password" value="Passwort" />
                <x-password-field id="password" name="password" feld="password" required />
            </div>

            <label for="remember_me" class="mt-5 inline-flex w-fit cursor-pointer items-center">
                <input id="remember_me" type="checkbox" name="remember"
                    class="rounded border-gray-300 text-cerulean-600 shadow-xs focus:ring-cerulean-500">
                <span class="ml-2 text-sm text-gray-600 dark:text-gray-300">Angemeldet bleiben</span>
            </label>

            <x-input.button class="mt-7" size="blatt" label="Anmelden" />
        </form>

        {{-- only where it works: on the address the passkeys belong to (resources/js/passkeys.js) --}}
        @if ($passkeys)
            <div x-data="passkeyAnmeldung({{ Js::from([
                    'origin' => config('passkeys.allowed_origins')[0],
                    'optionsUrl' => route('passkey.login-options', absolute: false),
                    'loginUrl' => route('passkey.login', absolute: false),
                ]) }})" x-show="bereit" x-cloak data-passkey-login>
                <div class="my-5 flex items-center gap-3 text-xs text-gray-500 dark:text-gray-400">
                    <span class="h-px flex-1 bg-gray-200 dark:bg-gray-700"></span>oder<span class="h-px flex-1 bg-gray-200 dark:bg-gray-700"></span>
                </div>
                <x-input.button type="button" size="blatt" color="gray" x-on:click="anmelden()" x-bind:disabled="busy">
                    <x-icon name="key" class="h-5 w-5" sw="1.5" />Mit Passkey anmelden
                </x-input.button>
                <p x-show="fehler" x-cloak x-text="fehler" role="alert" class="mt-3 text-sm text-red-600 dark:text-red-400"></p>
            </div>
        @endif

        <x-slot:fuss>Apps als Debian-LXC auf Proxmox VE ausrollen.</x-slot:fuss>
    </x-anmeldeblatt>
</x-layouts::guest>
