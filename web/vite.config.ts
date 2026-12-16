import react from '@vitejs/plugin-react';
import { defineConfig } from 'vitest/config';

// Where the local edge gateway listens. It fronts the API, Keycloak and the
// object store on one origin.
const edge = process.env.EDGE_URL ?? 'http://localhost:8080';

// changeOrigin rewrites the Host header to the edge's. That is required for
// /documents: presigned upload URLs are signed for the edge's host, and the
// object store rejects a request whose Host differs from the signed one.
const toEdge = { target: edge, changeOrigin: true };

export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    strictPort: true,
    proxy: {
      '/v1': toEdge,
      '/realms': toEdge,
      '/resources': toEdge,
      '/documents': toEdge,
    },
  },
  build: {
    target: 'es2022',
    sourcemap: true,
  },
  test: {
    environment: 'node',
    include: ['src/**/*.test.ts'],
  },
});
