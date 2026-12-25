/*
 * What the parts of internal/ui need in the browser. The look and most of the behaviour come from PK95 Design
 * (public/pk95/pk95-ui.js, window.pk95ui); here is what ties it to Livewire and Alpine. A copy of
 * resources/js/parts.js of PK95 Core v2.1.0: Core shows the same pages.
 */

export async function copyToClipboard(value) {
    try {
        await navigator.clipboard.writeText(value);
    } catch (e) { // without HTTPS there is no clipboard API
        const ta = document.createElement('textarea');
        ta.value = value;
        ta.setAttribute('readonly', '');
        ta.style.position = 'fixed';
        ta.style.opacity = '0';
        (document.querySelector('dialog[open]') ?? document.body).appendChild(ta);
        ta.select();
        document.execCommand('copy');
        ta.remove();
    }
}

// ---- messages: those of the request before (on the body) and the event "notice" of a page ----
function flash() {
    const { flashSuccess, flashError } = document.body.dataset;
    if (flashSuccess) window.pk95ui.toast('success', flashSuccess);
    if (flashError) window.pk95ui.toast('error', flashError);
    delete document.body.dataset.flashSuccess;
    delete document.body.dataset.flashError;
}

// ---- fields the design draws itself, across an update of the page ----------------------------
// The script of the design puts elements around selects, dates, numbers and files. The server knows nothing of
// them, so the new HTML gets the same elements before Livewire compares it with the page. Without this every update
// would build the fields anew: the focus and an open list would be gone.
const DRAWN = '.pk-combo, .pk-date, .pk-number, .pk-file';
const FIELD = 'select, input:not([type=hidden]), textarea';
const BINDINGS = ['id', 'wire:model', 'wire:model.live', 'x-model', 'name', 'aria-label'];

// Every field by a name that stays the same: its first binding and how often that came before.
function named(root) {
    const seen = {}, out = new Map();
    for (const field of root.querySelectorAll(FIELD)) {
        const by = BINDINGS.find((a) => field.hasAttribute(a));
        if (!by || field.closest('.pk-popup')) continue;
        const key = `${field.tagName} ${by}=${field.getAttribute(by)}`;
        seen[key] = (seen[key] ?? 0) + 1;
        out.set(`${key} ${seen[key]}`, field);
    }
    return out;
}

const charts = new WeakMap(); // the numbers a chart gets after the update

function carry(el, toEl) {
    let next = null;
    for (const [key, field] of named(el)) {
        const wrap = field.closest(DRAWN);
        if (!wrap && field.tagName !== 'TEXTAREA') continue;
        const fresh = (next ??= named(toEl)).get(key);
        if (!fresh || fresh.closest(DRAWN)) continue;
        if (field.tagName === 'TEXTAREA') { // the height the script gave it
            if (field.style.cssText) fresh.style.cssText = field.style.cssText;
            continue;
        }
        // the field that stays needs what the script set on it
        for (const name of ['tabindex', 'aria-hidden', 'title']) {
            if (field.hasAttribute(name)) fresh.setAttribute(name, field.getAttribute(name));
        }
        fresh.classList.add(...field.classList);
        const copy = wrap.cloneNode(true);
        const place = [...copy.querySelectorAll(FIELD)].find((f) => BINDINGS.every((a) => f.getAttribute(a) === field.getAttribute(a)) && f.tagName === field.tagName);
        if (!place) continue;
        fresh.replaceWith(copy);
        place.replaceWith(fresh);
    }

    const [now, then] = [el, toEl].map((root) => [...root.querySelectorAll('[data-pk-chart]')]);
    now.forEach((chart, i) => {
        const fresh = then[i];
        const [source, data] = [chart, fresh].map((c) => c?.querySelector('script[type="application/json"]')?.textContent);
        if (data === undefined || source === undefined) return;
        fresh.classList.add(...chart.classList);
        fresh.replaceChildren(...[...chart.childNodes].map((n) => n.cloneNode(true)));
        if (data !== source) charts.set(chart, data);
    });

    // what the user folded out stays so
    for (const open of el.querySelectorAll('details[data-keep-open][open]')) {
        toEl.querySelector(`details[data-keep-open="${CSS.escape(open.dataset.keepOpen)}"]`)?.setAttribute('open', '');
    }
    // a group of the menu that is folded out stays so
    for (const group of el.querySelectorAll('details[data-pk-remember][open]')) {
        toEl.querySelector(`details[data-pk-remember="${CSS.escape(group.dataset.pkRemember)}"]`)?.setAttribute('open', '');
    }
}

function settle(el) {
    for (const wrap of el.querySelectorAll(DRAWN)) wrap.querySelector(FIELD)?.dispatchEvent(new Event('pk-sync'));
    for (const chart of el.querySelectorAll('[data-pk-chart]')) {
        const data = charts.get(chart);
        if (data === undefined) continue;
        charts.delete(chart);
        chart.querySelector('script[type="application/json"]').textContent = data;
        window.pk95ui.chart(chart, JSON.parse(data));
    }
}

/** What needs Livewire and the page; call once when the script loads. */
export function connectDesign() {
    flash();
    // wire:navigate copies the <html> attributes of the new page, which drops the theme and the folded menu:
    // set them again right when the page is swapped, so nothing flashes.
    document.addEventListener('livewire:navigating', (e) => e.detail?.onSwap?.(() => window.pk95ApplyTheme()));
    document.addEventListener('livewire:navigated', () => {
        window.pk95ApplyTheme();
        flash();
    });

    document.addEventListener('livewire:init', () => {
        window.Livewire.hook('morph', ({ el, toEl }) => carry(el, toEl));
        window.Livewire.hook('morphed', ({ el }) => settle(el));
        window.Livewire.on('notice', (detail) => {
            const { kind, text } = Array.isArray(detail) ? detail[0] : detail;
            window.pk95ui.toast(kind === 'error' ? 'error' : 'success', text);
        });
        // ProxApps or the way to it is gone: the strip below the top bar says so, no question about reloading
        window.Livewire.interceptRequest(({ onError, onFailure }) => {
            onFailure(() => window.pk95ui.checkConnection());
            onError(({ response, preventDefault }) => {
                if (![502, 503, 504].includes(response?.status)) return;
                preventDefault();
                window.pk95ui.checkConnection();
            });
        });
    });

    // With the arrow keys the script of the design moves on to the next tab; the page has to follow.
    document.addEventListener('keydown', (e) => {
        if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft') return;
        const tab = document.activeElement;
        if (e.target.matches?.('.pk-tabs [role=tab]') && tab !== e.target && tab.matches('.pk-tabs [role=tab][wire\\:click]')) tab.click();
    });
}

/** Registers the Alpine parts; call on "alpine:init". */
export function registerParts(Alpine) {
    // ---- copy to clipboard: $kopieren(text) sets `copied` on the surrounding x-data ----
    Alpine.magic('kopieren', (el) => async (value) => {
        await copyToClipboard(String(value ?? ''));
        const data = Alpine.$data(el);
        if (data && 'copied' in data) {
            data.copied = true;
            setTimeout(() => { data.copied = false; }, 1500);
        }
    });

    Alpine.magic('fokus', () => (target) => setTimeout(() => target?.focus(), 30));

    // ---- question before something happens (ui.Ask) ---------------------------------------
    // $store.confirm.ask({ title, text, button, tone: 'red'|'blue', ok: () => $wire.delete(1) })
    Alpine.store('confirm', {
        open: false,
        async ask({ title = 'Wirklich fortfahren?', text = '', button = 'Bestätigen', tone = 'red', ok }) {
            if (this.open) return;
            this.open = true;
            const yes = await window.pk95ui.confirm({ title, text, button, tone });
            this.open = false;
            if (yes) ok?.();
        },
    });

    // ---- write-only fields ------------------------------------------------------------------
    // Inputs with data-secret="<key>" (passwords, tokens of an app) are never bound to a property of the page, so the
    // value never sits in the state that goes back to the browser. secrets() collects the filled ones as {key: value}
    // for the call that saves them.
    const collectSecrets = (root) => Object.fromEntries([...root.querySelectorAll('[data-secret]')]
        .filter((el) => el.value !== '').map((el) => [el.dataset.secret, el.value]));
    Alpine.data('secretFields', () => ({
        secrets() {
            return collectSecrets(this.$root);
        },
    }));

    // ---- form over the page (ui.Modal) -------------------------------------------------------
    // The page decides whether it is there. Here: on top of everything, the focus in the first field and afterwards
    // back on the button it came from. Only X and "Abbrechen" close it and ask before changes are lost.
    let modalsOpen = 0;
    Alpine.data('modal', (cfg) => ({
        dirty: false,
        returnTo: null,
        returnSel: null,
        secrets() {
            return collectSecrets(this.$refs.body);
        },
        init() {
            const a = document.activeElement;
            if (a && a !== document.body && !this.$root.contains(a)) {
                this.returnTo = a;
                // the button may be replaced by an update: find it again by its action
                const click = a.getAttribute('wire:click');
                this.returnSel = click ? `[wire\\:click="${click.replace(/["\\]/g, '\\$&')}"]` : null;
            }
            if (modalsOpen++ === 0) document.documentElement.classList.add('overflow-hidden');
            this.$root.close();
            this.$root.showModal();
            this.$nextTick(() => this.focusFirst());
        },
        destroy() {
            modalsOpen = Math.max(0, modalsOpen - 1);
            if (modalsOpen === 0) document.documentElement.classList.remove('overflow-hidden');
            const [back, sel] = [this.returnTo, this.returnSel];
            setTimeout(() => {
                const el = back?.isConnected ? back : (sel ? document.querySelector(sel) : null);
                el?.focus();
            }, 30);
        },
        focusFirst() {
            const shown = (el) => el.getClientRects().length > 0;
            // [data-modal-focus] picks the start element (e.g. the active tab instead of a search field, which would
            // open the keyboard on a phone)
            const first = [...this.$refs.body.querySelectorAll('[data-modal-focus]')].find(shown)
                ?? [...this.$refs.body.querySelectorAll('input:not([disabled]):not([type=hidden]), select:not([disabled]), textarea:not([disabled])')].find(shown);
            first?.focus();
        },
        close() {
            this.$wire.call(cfg.close);
        },
        requestClose() {
            if (!this.dirty) {
                this.close();
                return;
            }
            Alpine.store('confirm').ask({
                title: 'Änderungen verwerfen?', text: 'Was du in diesem Formular geändert hast, wird nicht gespeichert.',
                button: 'Verwerfen', ok: () => this.close(),
            });
        },
    }));
}
