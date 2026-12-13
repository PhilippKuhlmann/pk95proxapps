{{-- The user menu top right - button and dropdown (DokuVault markup, Flowbite replaced by Alpine).
     The standalone interface of an app (UI kit) passes the name, its logout address, its CSRF
     field and its passkey page (account), and has no app links. --}}
@props(['name' => null, 'initials' => null, 'logout' => null, 'csrf' => null, 'account' => null])
@php($username = $name ?? auth()->user()?->username)

<div class="relative" x-data="{ offen: false }" x-on:click.outside="offen = false" x-on:keydown.escape.window="offen = false">
    {{-- PK95 Backup's .user-chip: a 30px circle with the first two letters (cerulean-100/700,
         13px bold) and the name next to it; up to 720px only the circle. --}}
    <button type="button" x-on:click="offen = ! offen" :aria-expanded="offen.toString()" data-tip="{{ $username }}"
        data-user-chip
        class="flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-sm/normal font-medium text-gray-700 transition-colors
               hover:bg-gray-100 focus:outline-hidden focus-visible:ring-2 focus-visible:ring-cerulean-500
               max-[480px]:px-1.5 dark:text-gray-200 dark:hover:bg-gray-700">
        <span class="sr-only">Benutzermenü öffnen</span>
        <span class="grid h-[30px] w-[30px] shrink-0 place-items-center rounded-full bg-cerulean-100 text-[13px]/normal font-bold uppercase text-cerulean-700"
            aria-hidden="true">{{ $initials ?? mb_substr($username ?? '?', 0, 2) }}</span>
        <span class="max-w-40 truncate max-[720px]:hidden" aria-hidden="true">{{ $username }}</span>
    </button>

    <div x-show="offen" x-cloak
        x-transition:enter="transition ease-out duration-100" x-transition:enter-start="opacity-0 scale-95"
        x-transition:leave="transition ease-in duration-75" x-transition:leave-end="opacity-0 scale-95"
        class="absolute right-0 mt-2 z-50 min-w-56 rounded-lg border border-chathams-blue-200 bg-white text-base
               shadow-xl dark:border-gray-700 dark:bg-gray-800">

        <div class="border-b border-chathams-blue-100 px-4 py-3 dark:border-gray-700">
            <p class="truncate text-sm text-gray-900 dark:text-gray-100">Angemeldet als</p>
            <p class="mt-0.5 truncate font-mono text-xs text-gray-500 dark:text-gray-400">{{ $username }}</p>
        </div>

        @if ($logout === null)
        <ul class="py-1">
            <li>
                <x-dropdown-link :href="route('profile.edit')">
                    <x-icon name="key" class="h-4 w-4 shrink-0 text-gray-400" sw="1.5" />
                    Passwort und Passkeys
                </x-dropdown-link>
            </li>
            <li>
                <x-dropdown-link :href="route('settings')">
                    <x-icon name="cog" class="h-4 w-4 shrink-0 text-gray-400" sw="1.5" />
                    Einstellungen
                </x-dropdown-link>
            </li>
        </ul>
        @elseif ($account !== null)
        <ul class="py-1">
            <li>
                <x-dropdown-link :href="$account">
                    <x-icon name="key" class="h-4 w-4 shrink-0 text-gray-400" sw="1.5" />
                    Passkeys
                </x-dropdown-link>
            </li>
        </ul>
        @endif

        <div class="border-t border-chathams-blue-100 py-1 dark:border-gray-700">
            <form method="POST" action="{{ $logout ?? route('logout') }}">
                @if ($csrf === null)
                    @csrf
                @else
                    {{ $csrf }}
                @endif
                <button type="submit"
                    class="flex w-full items-center gap-2.5 px-4 py-2 text-sm transition-colors text-red-600 hover:bg-red-50 hover:text-red-700 dark:text-red-400 dark:hover:bg-red-900/30 dark:hover:text-red-300">
                    <x-icon name="logout" class="h-4 w-4 shrink-0" sw="1.5" />
                    Abmelden
                </button>
            </form>
        </div>
    </div>
</div>
