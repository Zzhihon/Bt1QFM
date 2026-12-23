import { defineConfig, loadEnv } from 'vite'
import react from '@vitejs/plugin-react'
import fs from 'fs'
import path from 'path'

// https://vitejs.dev/config/
export default defineConfig(({ mode }) => {
  // 加载环境变量
  const env = loadEnv(mode, process.cwd(), '')
  
  return {
    base: '/1qfm/',
    plugins: [
      react(),
      {
        name: 'remove-config-folder-after-build',
        closeBundle() {
          const configPath = path.resolve(__dirname, 'dist/config')
          if (fs.existsSync(configPath)) {
            fs.rmSync(configPath, { recursive: true, force: true })
            console.log('[vite] 已移除 dist/config 文件夹')
          }
        }
      }
    ],
    build: {
      rollupOptions: {
        output: {
          manualChunks: {
            'react-vendor': ['react', 'react-dom'],
            // 播放器内核体积最大、版本最稳定：单独成块，业务代码发版时浏览器缓存不失效
            'hls-vendor': ['hls.js']
          }
        }
      },
      chunkSizeWarningLimit: 1000
    },
    server: {
      proxy: {
        '/api': {
          target: env.VITE_BACKEND_URL || 'http://localhost:8080',
          changeOrigin: true,
        },
        '/streams': {
          target: env.VITE_BACKEND_URL || 'http://localhost:8080',
          changeOrigin: true,
        },
        '/static': {
          target: env.VITE_BACKEND_URL || 'http://localhost:8080',
          changeOrigin: true,
        }
      }
    }
  }
})