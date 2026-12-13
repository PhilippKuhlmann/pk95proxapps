<?php

namespace App\Http\Controllers;

use App\Http\Controllers\Auth\LoginController;
use Illuminate\Http\RedirectResponse;
use Illuminate\Http\Request;
use Illuminate\Http\Response;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Hash;
use Illuminate\Support\Facades\RateLimiter;
use Illuminate\Support\MessageBag;
use Illuminate\Support\Str;
use Illuminate\Validation\ValidationException;
use Illuminate\View\View;

/**
 * "Passwort und Passkeys" for the signed-in user.
 */
class ProfileController extends Controller
{
    public function edit(): View
    {
        return view('profile.edit');
    }

    public function update(Request $request): RedirectResponse
    {
        $user = $request->user();
        $current = (string) $request->input('current');
        $password = (string) $request->input('password');

        $errors = new MessageBag;
        if (! Hash::check($current, $user->password)) {
            $errors->add('current', 'Das aktuelle Passwort ist falsch.');
        }
        if (strlen($password) < 10) {
            $errors->add('password', 'Mindestens 10 Zeichen.');
        } elseif ($password !== (string) $request->input('password2')) {
            $errors->add('password2', 'Die Passwörter stimmen nicht überein.');
        }

        if ($errors->isNotEmpty()) {
            return redirect()->route('profile.edit')->withErrors($errors);
        }

        // A new password ends every other login: a fresh remember token invalidates all
        // "angemeldet bleiben" cookies, and the user's other sessions are deleted.
        $user->forceFill(['password' => $password]);
        $user->setRememberToken(Str::random(60));
        $user->save();
        $request->session()->regenerate(true);
        static::deleteOtherSessions($user->getAuthIdentifier(), $request->session()->getId());

        return redirect()->route('profile.edit')->with('success', 'Passwort geändert.');
    }

    /** The password again before passkeys change (middleware password.confirm); limited like the login. */
    public function confirm(Request $request): Response
    {
        $key = 'confirm-password:'.$request->user()->getAuthIdentifier();
        abort_if(RateLimiter::tooManyAttempts($key, LoginController::MAX_ATTEMPTS), 429);

        if (! Hash::check((string) $request->input('password'), $request->user()->password)) {
            RateLimiter::hit($key, LoginController::DECAY);

            throw ValidationException::withMessages(['password' => 'Das Passwort ist falsch.']);
        }
        RateLimiter::clear($key);
        $request->session()->passwordConfirmed();

        return response()->noContent();
    }

    /** Remove all stored sessions of this user except the current one (database driver). */
    public static function deleteOtherSessions(int|string $userId, string $currentId): void
    {
        if (config('session.driver') !== 'database') {
            return;
        }
        DB::connection(config('session.connection'))->table(config('session.table', 'sessions'))
            ->where('user_id', $userId)
            ->where('id', '!=', $currentId)
            ->delete();
    }
}
