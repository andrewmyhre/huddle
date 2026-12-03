import { defineConfig } from 'vitest/config';

export default defineConfig({
  test: {
    // dist/ holds tsc's compiled copies of src/*.test.ts; run the sources.
    exclude: ['**/node_modules/**', '**/dist/**'],
  },
});
