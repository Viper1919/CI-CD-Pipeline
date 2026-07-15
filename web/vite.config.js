import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// In development the frontend is served by Vite and the API by the Go
// apiserver — the proxy below stitches them onto one origin. In production the
// apiserver serves the built dist/ itself (STATIC_DIR), so no proxy exists and
// the same relative "/api/..." URLs keep working.
export default defineConfig({
  plugins: [react()],
  server: {
    proxy: {
      '/api': 'http://localhost:8081',
    },
  },
})
