import path from 'node:path';
import react from '@vitejs/plugin-react';
import { defineConfig, Plugin } from 'vite';

// Bootswatch @imports Lato from Google Fonts; serve the bundled copy instead
const GOOGLE_FONTS_CSS = 'https://fonts.googleapis.com/css2?family=Lato:wght@400;700&display=swap';
const LOCAL_FONTS_CSS = path.resolve(import.meta.dirname, 'resources/fonts/lato.css');

const localFontsPlugin: Plugin = {
    name: 'foxcaves-local-fonts',
    enforce: 'pre',
    transform: (code, id) => {
        return id.endsWith('.css') && code.includes(GOOGLE_FONTS_CSS)
            ? { code: code.split(GOOGLE_FONTS_CSS).join(LOCAL_FONTS_CSS), map: null }
            : null;
    },
};

const proxyHeaders = { Host: 'foxcav.es' };

// eslint-disable-next-line import-x/no-default-export
export default defineConfig(({ command }) => {
    return {
        // The dev server serves the SPA at the root; production assets live under /static/
        base: command === 'build' ? '/static/' : '/',
        plugins: [react(), localFontsPlugin],
        define: {
            GIT_REVISION: JSON.stringify(process.env.GIT_REVISION ?? ''),
        },
        build: {
            outDir: 'build',
            assetsDir: '.',
            // The CSP does not allow data: fonts, so never inline assets
            assetsInlineLimit: 0,
            sourcemap: true,
            chunkSizeWarningLimit: 1024,
        },
        server: {
            proxy: {
                '/api/v1/ws': {
                    target: 'wss://foxcav.es:443',
                    changeOrigin: true,
                    ws: true,
                    headers: proxyHeaders,
                },
                '/api': {
                    target: 'https://foxcav.es:443',
                    changeOrigin: true,
                    headers: proxyHeaders,
                },
            },
        },
    };
});
