import { defineConfig } from 'vitest/config'
import react from '@vitejs/plugin-react'
import path from 'path'

// Frontend unit tests/coverage (vitest + jsdom). Shares the @ alias with vite.config.ts.
// Coverage thresholds rise step by step as rounds advance; the target is 98% (see docs/guide/testing.md).
export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
    },
  },
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['./src/test/setup.ts'],
    include: ['src/**/*.test.{ts,tsx}'],
    // 68 files running fully parallel fight for CPU on 16 cores; antd instrumented first renders get dragged into timeouts;
    // cap at half the workers for stability (similar total duration, flaky rate drops to zero)
    maxWorkers: 8,
    // antd component first renders slow down markedly under coverage instrumentation (the default 5s times out);
    // with instrumentation + 8 workers the heavy Backups form cases measure 63s+ in practice, relaxed to 120s;
    // 2026-09-26: under external high load (load 50-180 on 16 cores), different cases in the same file in sequence
    // blew through 120s (green in isolation, pure timing flake); following the M7 precedent relaxed again to 300s —
    // the timeout cap only affects how long failure detection waits, not assertion semantics
    testTimeout: 300000,
    coverage: {
      provider: 'v8',
      reporter: ['text', 'lcov'],
      include: ['src/**/*.{ts,tsx}'],
      exclude: [
        'src/main.tsx',
        'src/test/**',
        'src/**/*.d.ts',
        // type definitions and pure data constants have no logic branches
        'src/types/**',
      ],
    },
  },
})
