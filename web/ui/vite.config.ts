import { defineConfig, loadEnv } from 'vite'
import react from '@vitejs/plugin-react'

// https://vitejs.dev/config/
export default defineConfig(({ mode }) => {
  // 前端只用同源的相对地址（见 src/utils/socket.ts 的 wsUrl）：生产由 nginx 反代，开发时由这里代理到后端
  const backend = { target: loadEnv(mode, process.cwd(), '').VITE_BACKEND_URL || 'http://localhost:8080', changeOrigin: true }

  return {
    base: '/1qfm/',
    plugins: [react()],
    build: {
      rollupOptions: {
        output: {
          manualChunks: {
            'react-vendor': ['react', 'react-dom'],
          }
        }
      },
      chunkSizeWarningLimit: 1000
    },
    server: {
      proxy: {
        '/api': backend,
        '/streams': backend,
        '/static': backend,
        '/ws': { ...backend, ws: true },
      }
    }
  }
})
