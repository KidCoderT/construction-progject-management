import { writeFileSync } from 'node:fs';
import { defineConfig } from 'vite';

export default defineConfig({
  root: 'web',
  base: '/projects/',
  build: { outDir: 'dist', emptyOutDir: true },
  // web/dist is embedded into the Go binary; keep its placeholder so `go build` works on a clean checkout.
  plugins: [{ name: 'keep-gitkeep', closeBundle: () => writeFileSync('web/dist/.gitkeep', '') }],
  server: {
    port: 5173,
    strictPort: true,
    proxy: { '/projects/api': { target: 'http://127.0.0.1:3000', changeOrigin: true } },
  },
});
