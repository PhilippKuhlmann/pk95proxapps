import { registerPasskeys } from './passkeys';
import { connectDesign, registerParts } from './parts';

/*
 * PK95 ProxApps UI behaviour. The look and most of the behaviour come from PK95 Design (public/pk95), the parts
 * that tie it to Livewire from parts.js. Alpine comes with the standard Livewire bundle, so everything here is
 * registered on 'alpine:init' (this module runs before Livewire starts Alpine).
 */

connectDesign();

// ---- never lose typed input --------------------------------------------------------------
// A form of the page notes when something was typed into it (pk95-ui.js reports its own fields with dispatchEvent,
// so isTrusted is not asked). A page swapped by wire:navigate starts clean.
// It is kept here, not on the form: Livewire's update would take an attribute away again.
let typed = false;
document.addEventListener('input', markDirty, true);
document.addEventListener('change', markDirty, true);
function markDirty(e) {
    if (e.target.closest?.('main form') && !e.target.closest('[data-pk-search], [data-search]')) typed = true;
}
// A save only counts when it went through: the answer came and the form shows no error. A refused save, an expired
// sign-in or a lost connection keep the input marked.
let saving = null;
document.addEventListener('submit', (e) => { if (e.target.closest?.('main')) saving = e.target; }, true);
document.addEventListener('livewire:navigated', () => { typed = false; saving = null; });
const unsaved = () => typed || !!document.querySelector('dialog[open][data-dirty]');
const refused = (form) => !form.isConnected ? false : !!form.querySelector('[aria-invalid="true"], [role="alert"]');
document.addEventListener('livewire:init', () => {
    window.Livewire.interceptRequest(({ onSuccess, onError, onFailure }) => {
        const form = saving;
        if (!form) return;
        saving = null;
        onSuccess(() => {
            typed = false; // so that a redirect after the save does not ask
            setTimeout(() => { if (refused(form)) typed = true; }, 50);
        });
        onError(() => { saving = null; });
        onFailure(() => { saving = null; });
    });
});

// ---- a failed save leaves the form usable ---------------------------------------------------
// wire:submit locks the submit button and makes the fields read-only; wire:loading.attr="disabled" on the same button
// then notes "disabled" as its state from before. When the request fails, Livewire unlocks the form and the loading
// state puts "disabled" back: the button stays locked for good (on success the new HTML replaces it). So the state
// of every field is noted before Livewire locks it, and given back once a request without success has finished.
let locked = null; // { form, fields: [[element, disabled, readonly]] }
let resend = null; // the form to send once more after signing in again
document.addEventListener('submit', (e) => {
    const form = e.target;
    if (!form.closest?.('main')) return;
    locked = { form, fields: [...form.querySelectorAll('button, input, select, textarea, fieldset')].map((el) => [el, el.getAttribute('disabled'), el.getAttribute('readonly')]) };
}, true);
function unlock(state) {
    for (const [el, disabled, readonly] of state.fields) {
        if (!el.isConnected) continue;
        if (disabled === null) el.removeAttribute('disabled'); else el.setAttribute('disabled', disabled);
        if (readonly === null) el.removeAttribute('readonly'); else el.setAttribute('readonly', readonly);
    }
}
document.addEventListener('livewire:init', () => {
    window.Livewire.interceptMessage(({ message, onError, onFailure, onSuccess, onFinish }) => {
        const state = locked && message.component?.el?.contains(locked.form) ? locked : null;
        if (!state) return;
        locked = null;
        let failed = false;
        onError(() => { failed = true; resend = state.form; });
        onFailure(() => { failed = true; });
        onSuccess(() => { resend = null; });
        onFinish(() => { if (failed) setTimeout(() => unlock(state), 0); }); // after Livewire's own undoing
    });
});

// Leaving a page with unsaved input asks first: through a link of the page, the menu or by closing the tab.
const askLeave = () => window.pk95ui.confirm({ title: 'Änderungen verwerfen?', text: 'Was du hier eingegeben hast, ist noch nicht gespeichert.', button: 'Verwerfen' });
document.addEventListener('click', (e) => {
    const a = e.target.closest?.('a[href]');
    if (!a || !unsaved() || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const href = a.getAttribute('href');
    if (a.target === '_blank' || href.startsWith('#') || a.hasAttribute('download') || new URL(a.href, location.href).origin !== location.origin) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    askLeave().then((yes) => {
        if (!yes) return;
        typed = false;
        if (a.hasAttribute('wire:navigate') && window.Livewire?.navigate) window.Livewire.navigate(a.href);
        else location.href = a.href;
    });
}, true);
window.addEventListener('beforeunload', (e) => {
    if (!unsaved()) return;
    e.preventDefault();
    e.returnValue = '';
});

// The sign-in is gone (a restart, signed out in another tab, the page open too long): Livewire answers 419. Signed in
// again in another tab, the page takes the new token and stays. With unsaved input the page stays and says so, the
// sign-in opens beside it; otherwise it reloads, and the server leads to the sign-in.
async function freshToken() {
    try {
        const res = await fetch(location.pathname + location.search, { credentials: 'same-origin', headers: { Accept: 'text/html' } });
        if (!res.ok || res.redirected) return false;
        const page = new DOMParser().parseFromString(await res.text(), 'text/html');
        const token = page.querySelector('meta[name="csrf-token"]')?.content;
        const meta = document.querySelector('meta[name="csrf-token"]');
        if (!token || !meta || token === meta.content) return false;
        meta.content = token;
        document.querySelectorAll('[data-csrf]').forEach((el) => el.setAttribute('data-csrf', token));
        document.querySelectorAll('input[name="_token"]').forEach((el) => { el.value = token; });
        return true;
    } catch {
        return false;
    }
}
function loggedOut() {
    if (document.querySelector('[data-logged-out]')) return;
    const note = document.createElement('div');
    note.className = 'pk-note pk-note--red m-3';
    note.setAttribute('role', 'alert');
    note.dataset.loggedOut = '';
    note.innerHTML = '<div><b>Du bist abgemeldet.</b> Deine Eingaben stehen noch hier. Melde dich in einem neuen Tab an und speichere dann noch einmal.</div>' +
        '<a class="pk-btn pk-btn--plain pk-btn--small" href="/login" target="_blank" rel="noopener">Neu anmelden</a>';
    document.querySelector('main')?.prepend(note);
}
let checking = false;
let renewed = 0; // when the page last took a new token: one message for several requests
document.addEventListener('livewire:init', () => {
    window.Livewire.interceptRequest(({ onError, onSuccess }) => {
        onSuccess(() => document.querySelector('[data-logged-out]')?.remove());
        onError(({ response, preventDefault }) => {
            if (response?.status !== 419) return;
            preventDefault(); // instead of Livewire's own question, in English
            if (checking) return;
            checking = true;
            freshToken().then((fresh) => {
                checking = false;
                if (fresh) {
                    document.querySelector('[data-logged-out]')?.remove();
                    const form = resend;
                    resend = null;
                    if (form?.isConnected) {
                        setTimeout(() => form.requestSubmit(), 50); // the save that failed, now with the new token
                    } else if (Date.now() - renewed > 5000) {
                        window.pk95ui.toast('success', 'Wieder angemeldet. Bitte noch einmal ausführen.');
                    }
                    renewed = Date.now();
                } else if (unsaved()) {
                    loggedOut();
                } else {
                    location.reload();
                }
            });
        });
    });
});

// ---- loading skeletons (internal/ui/skeleton.templ) -----------------------------
// When a deferred page or tile replaces its skeleton, the real content fades in briefly
// (150 ms) instead of switching hard. Not with reduced motion.
document.addEventListener('livewire:init', () => {
    const calm = window.matchMedia('(prefers-reduced-motion: reduce)');
    window.Livewire.hook('morph', ({ el, toEl }) => {
        if (el.hasAttribute('data-skeleton') && !toEl.hasAttribute('data-skeleton')) el.__fromSkeleton = true;
    });
    window.Livewire.hook('morphed', ({ el }) => {
        if (!el.__fromSkeleton) return;
        delete el.__fromSkeleton;
        if (!calm.matches) el.animate([{ opacity: 0 }, { opacity: 1 }], { duration: 150, easing: 'ease-out' });
    });
});

document.addEventListener('alpine:init', () => {
    const Alpine = window.Alpine;
    registerParts(Alpine);
    registerPasskeys(Alpine);

    // ---- live deployment log console --------------------------------------------------------
    // New lines follow only while the view is at the end: whoever scrolled up to read stays where they are.
    Alpine.data('deploymentLog', (initial) => ({
        lines: initial || [],
        autoscroll: true,
        init() {
            this.$nextTick(() => this.scrollDown());
        },
        append(lines) {
            if (!Array.isArray(lines) || !lines.length) return;
            const lastId = this.lines.length ? this.lines[this.lines.length - 1].id : 0;
            for (const l of lines) if (l.id > lastId) this.lines.push(l);
            if (this.lines.length > 5000) this.lines.splice(0, this.lines.length - 5000);
            if (this.autoscroll) this.$nextTick(() => this.scrollDown());
        },
        scrollDown() {
            const c = this.$refs.console;
            if (c) c.scrollTop = c.scrollHeight;
        },
        onScroll() {
            const c = this.$refs.console;
            this.autoscroll = c.scrollHeight - c.scrollTop - c.clientHeight < 40;
        },
        lineClass(l) {
            return {
                step: 'text-blue-text font-semibold pt-2',
                error: 'text-red-text font-semibold',
                success: 'text-green-text font-semibold',
                task: 'text-faint',
                out: 'text-console-ink',
            }[l.level] || 'text-faint';
        },
    }));
});
