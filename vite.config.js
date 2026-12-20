import { defineConfig } from 'vite';
import tailwindcss from '@tailwindcss/vite';

// Writes public/build, which main.go embeds; internal/ui finds the files by the manifest.
export default defineConfig({
    plugins: [tailwindcss()],
    base: '/build/',
    publicDir: false,
    build: {
        outDir: 'public/build',
        emptyOutDir: true,
        manifest: 'manifest.json',
        rollupOptions: { input: ['resources/css/app.css', 'resources/js/app.js'] },
    },
});
