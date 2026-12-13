import { browserSupportsWebAuthn, browserSupportsWebAuthnAutofill, startAuthentication, startRegistration } from '@simplewebauthn/browser';

/*
 * Passkeys: sign-in on the login page, adding and removing on the account page. The server side is
 * laravel/passkeys: GET options (challenge in the session), then POST the browser's answer.
 */

class HttpError extends Error {
    constructor(status, message) {
        super(message);
        this.status = status;
    }
}

async function request(method, url, body) {
    const response = await fetch(url, {
        method,
        credentials: 'same-origin',
        headers: {
            Accept: 'application/json',
            'X-CSRF-TOKEN': document.querySelector('meta[name="csrf-token"]')?.content ?? '',
            ...(body ? { 'Content-Type': 'application/json' } : {}),
        },
        body: body ? JSON.stringify(body) : undefined,
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok) throw new HttpError(response.status, data.errors?.password?.[0] ?? '');
    return data;
}

// Why passkeys do not work here; empty when they do. They are bound to the address in APP_URL.
function obstacle(origin) {
    const { protocol, hostname } = new URL(origin);
    const isIp = /^[\d.]+$/.test(hostname) || hostname.startsWith('[');
    if (isIp || (protocol !== 'https:' && hostname !== 'localhost')) {
        return 'Passkeys brauchen eine Domain mit HTTPS. Trage sie als APP_URL in die compose.yaml von ProxApps ein und öffne ProxApps dann darüber.';
    }
    if (window.location.origin !== origin) return `Passkeys funktionieren nur unter ${origin}. Öffne ProxApps über diese Adresse.`;
    if (!window.isSecureContext || !browserSupportsWebAuthn()) return 'Dieser Browser unterstützt keine Passkeys.';
    return '';
}

// Closed, timed out or replaced by another request: the user knows, no message needed.
const cancelled = (e) => ['NotAllowedError', 'AbortError'].includes(e?.name) || e?.code === 'ERROR_CEREMONY_ABORTED';

function explain(e, rejected) {
    if (e?.code === 'ERROR_AUTHENTICATOR_PREVIOUSLY_REGISTERED' || e?.name === 'InvalidStateError') return 'Auf diesem Gerät gibt es schon einen Passkey für dein Konto.';
    if (!(e instanceof HttpError)) return 'Das hat nicht geklappt. Bitte versuche es noch einmal.';
    if (e.status === 419 || e.status === 401) return 'Die Sitzung ist abgelaufen. Bitte lade die Seite neu.';
    if (e.status === 429) return 'Zu viele Versuche. Bitte warte einen Moment.';
    return e.status === 422 ? (e.message || rejected) : 'PK95 ProxApps hat nicht richtig geantwortet. Bitte versuche es noch einmal.';
}

export function registerPasskeys(Alpine) {
    Alpine.data('passkeyAnmeldung', ({ origin, optionsUrl, loginUrl }) => ({
        bereit: false,
        busy: false,
        fehler: '',
        init() {
            this.bereit = obstacle(origin) === '';
            this.vorschlagen();
        },
        // the browser offers the passkey in the user name field (conditional UI)
        async vorschlagen() {
            if (!this.bereit || !(await browserSupportsWebAuthnAutofill())) return;
            await this.pruefen(true);
        },
        async anmelden() {
            this.busy = true;
            this.fehler = '';
            const done = await this.pruefen(false);
            if (done) return;
            this.busy = false;
            this.vorschlagen();
        },
        async pruefen(useBrowserAutofill) {
            let answered = false;
            try {
                const { options } = await request('GET', optionsUrl);
                const credential = await startAuthentication({ optionsJSON: options, useBrowserAutofill });
                answered = true;
                const remember = document.getElementById('remember_me')?.checked ?? false;
                const { redirect } = await request('POST', loginUrl, { credential, remember });
                window.location.assign(redirect);
                return true;
            } catch (e) {
                // a failed suggestion stays silent until the user picked a passkey
                if (!cancelled(e) && (answered || !useBrowserAutofill)) {
                    this.fehler = explain(e, 'Dieser Passkey gilt hier nicht (mehr). Melde dich mit deinem Passwort an und lege ihn neu an.');
                }
                return false;
            }
        },
    }));

    Alpine.data('passkeyVerwaltung', ({ origin, optionsUrl, storeUrl, confirmUrl }) => ({
        bereit: false,
        grund: '',
        busy: false,
        fehler: '',
        name: '',
        passwort: '',
        passwortNoetig: false,
        offen: null,
        init() {
            this.grund = obstacle(origin);
            this.bereit = this.grund === '';
        },
        hinzufuegen() {
            return this.ausfuehren(async () => {
                const { options } = await request('GET', optionsUrl);
                const credential = await startRegistration({ optionsJSON: options });
                await request('POST', storeUrl, { name: this.name.trim(), credential });
                this.name = '';
                return 'Passkey hinzugefügt. Du kannst dich ab jetzt damit anmelden.';
            });
        },
        entfernen(url) {
            return this.ausfuehren(async () => {
                await request('DELETE', url);
                return 'Passkey entfernt.';
            });
        },
        // 423: the server wants the password first, then the same action runs again
        async ausfuehren(action) {
            this.busy = true;
            this.fehler = '';
            try {
                const text = await action();
                await this.$wire.$refresh();
                this.$dispatch('notice', { kind: 'success', text });
            } catch (e) {
                if (e instanceof HttpError && e.status === 423) {
                    this.offen = action;
                    this.passwortNoetig = true;
                    this.$fokus(this.$refs.passwort);
                } else if (!cancelled(e)) {
                    this.fehler = explain(e, 'Der Passkey ließ sich nicht anlegen. Bitte versuche es noch einmal.');
                }
            } finally {
                this.busy = false;
            }
        },
        async bestaetigen() {
            this.busy = true;
            this.fehler = '';
            try {
                await request('POST', confirmUrl, { password: this.passwort });
            } catch (e) {
                this.fehler = explain(e, 'Das Passwort ist falsch.');
                this.busy = false;
                return;
            }
            const action = this.offen;
            this.abbrechen();
            await this.ausfuehren(action);
        },
        abbrechen() {
            this.passwort = '';
            this.passwortNoetig = false;
            this.offen = null;
            this.fehler = '';
        },
    }));
}
