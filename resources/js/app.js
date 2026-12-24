import { registerPasskeys } from './passkeys';
import { connectDesign, registerParts } from './parts';

/*
 * PK95 ProxApps UI behaviour. The look and most of the behaviour come from PK95 Design (public/pk95), the parts
 * that tie it to Livewire from parts.js. Alpine comes with the standard Livewire bundle, so everything here is
 * registered on 'alpine:init' (this module runs before Livewire starts Alpine).
 */

connectDesign();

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
