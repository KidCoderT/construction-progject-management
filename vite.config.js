import { createHash } from 'node:crypto';
import { readFileSync, writeFileSync } from 'node:fs';
import { defineConfig } from 'vite';

// Emits web/sw.js as dist/sw.js with this build's hashed assets to precache and
// a version that changes whenever the app does, so browsers pick up the new worker.
const serviceWorker = {
  name: 'service-worker',
  apply: 'build',
  generateBundle(_, bundle) {
    const shell = ['./', ...Object.keys(bundle).filter((file) => file.startsWith('assets/'))];
    const source = readFileSync('web/sw.js', 'utf8');
    const version = createHash('sha256').update(JSON.stringify(shell)).update(readFileSync('web/index.html')).update(source).digest('hex').slice(0, 12);
    this.emitFile({ type: 'asset', fileName: 'sw.js', source: source.replace('__VERSION__', version).replace('__SHELL__', JSON.stringify(shell)) });
  },
};

export default defineConfig({
  root: 'web',
  base: '/projects/',
  build: { outDir: 'dist', emptyOutDir: true },
  // web/dist is embedded into the Go binary; keep its placeholder so `go build` works on a clean checkout.
  plugins: [serviceWorker, { name: 'keep-gitkeep', closeBundle: () => writeFileSync('web/dist/.gitkeep', '') }],
  server: {
    port: 5173,
    strictPort: true,
    proxy: { '/projects/api': { target: 'http://127.0.0.1:3000', changeOrigin: true } },
  },
});
