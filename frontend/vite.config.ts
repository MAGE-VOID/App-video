import { createLogger, defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

const logger = createLogger()
const reportError = logger.error.bind(logger)

logger.error = (message, options) => {
  const error = options?.error as { code?: string } | null | undefined
  if (error?.code === 'ECONNRESET' && message.includes('ws proxy')) return
  reportError(message, options)
}

// https://vite.dev/config/
export default defineConfig({
  customLogger: logger,
  plugins: [react()],
  server: {
    proxy: {
      '/api': {
        target: 'http://localhost:8081',
        changeOrigin: false,
        ws: true,
      },
      '/media': {
        target: 'http://localhost:8081',
        changeOrigin: false,
      },
    },
  },
})
