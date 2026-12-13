import { initThemeToggle, registerPk95 } from '../ui-kit/pk95.js';
import { registerPasskeys } from './passkeys';

/*
 * ProxApps UI behaviour. Alpine comes with the standard Livewire bundle, so everything
 * here is registered on 'alpine:init' (this module runs before Livewire starts Alpine).
 * Theme toggle, tooltips, confirm dialog, form dialogs, toasts and combobox come from the
 * PK95 UI kit: resources/ui-kit/pk95.js is a copy of ui-kit/src/pk95.js of PK95 Core v1.35.0.
 */

// wire:navigate copies the <html> attributes of the new page, which drops "dark": apply the
// theme again right when the page is swapped (no light flash), and wire up the new toggle.
document.addEventListener('livewire:navigating', (e) => {
    e.detail?.onSwap?.(() => window.pk95ApplyTheme?.());
});
document.addEventListener('livewire:navigated', () => {
    window.pk95ApplyTheme?.();
    initThemeToggle();
});

document.addEventListener('alpine:init', () => {
    const Alpine = window.Alpine;
    registerPk95(Alpine);
    registerPasskeys(Alpine);

    // ---- live deployment log console --------------------------------------------------------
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
                step: 'text-cerulean-300 font-semibold pt-2',
                error: 'text-red-400 font-semibold',
                success: 'text-emerald-400 font-semibold',
                task: 'text-gray-400',
                out: 'text-gray-200',
            }[l.level] || 'text-gray-300';
        },
    }));
});
