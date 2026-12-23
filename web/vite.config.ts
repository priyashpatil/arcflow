import { mkdirSync, writeFileSync } from 'node:fs';
import { tanstackRouter } from '@tanstack/router-plugin/vite';
import { defineConfig } from 'vite';

export default defineConfig({
  plugins: [
    tanstackRouter({ target: 'react', autoCodeSplitting: true }),
    {
      // emptyOutDir removes the committed placeholder that keeps go:embed happy.
      name: 'keep-gitkeep',
      closeBundle() {
        mkdirSync('dist', { recursive: true });
        writeFileSync('dist/.gitkeep', '');
      },
    },
  ],
  build: { outDir: 'dist', assetsDir: 'assets', emptyOutDir: true },
  server: {
    proxy: { '/api': { target: 'http://127.0.0.1:8090', changeOrigin: false } },
  },
});
