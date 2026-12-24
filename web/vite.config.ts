import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

export default defineConfig({
  plugins: [
    tailwindcss(),
    react(),
  ],
  server: {
    proxy: {
      // [F1209-36] WebSocket upgrade proxying so the presence control channel reaches the backend in dev
      '/api': { target: 'http://localhost:8420', ws: true },
    },
  },
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['./src/test-setup.ts'],
    // [F1224-249] The image build runs these too. On a starved builder a 100 ms
    // test can stall past the 5 s default; a real hang still fails.
    testTimeout: 20_000,
  },
})
