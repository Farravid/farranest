import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

export default defineConfig({
  base: './',
  plugins: [react()],
  build: {
    outDir: 'dist',
    assetsInlineLimit: 0, // CSP: fonts and icons as files, never data: URIs for scripts/styles
    sourcemap: false,
    target: 'es2022',
  },
})
