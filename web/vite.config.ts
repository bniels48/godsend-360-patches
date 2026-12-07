import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

export default defineConfig({
  plugins: [react()],
  base: '/ui/',
  // Build straight into the folder the Go server embeds (go:embed webui).
  build: { outDir: '../src/server/interfaces/http/webui', emptyOutDir: true },
  server: {
    proxy: Object.fromEntries(
      ['/browse', '/cache-status', '/cache-refresh', '/data', '/content', '/saves', '/tools', '/config', '/queue', '/register', '/trigger', '/ftp', '/disc-info', '/rxea', '/webui'].map(path => [
        path,
        { target: process.env.GODSEND_DEV_BACKEND || 'http://10.77.15.115:8080', changeOrigin: true },
      ]),
    ),
  },
})
