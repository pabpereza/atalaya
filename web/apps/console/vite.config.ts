/*
Copyright 2026 Pablo Pérez.

Part of Atalaya, developed as the Trabajo Fin de Estudios (bachelor's thesis)
of the Grado en Ingeniería Informática at UNIR (Universidad Internacional de
La Rioja). Author: Pablo Pérez.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

/// <reference types="vitest" />
import react from '@vitejs/plugin-react';
import { readFileSync } from 'node:fs';
import { Agent } from 'node:https';
import { defineConfig, loadEnv } from 'vite';

// In production the BFF serves this application, its own API under /api/v1 and
// the Kubernetes API under /k8s (docs/bff-api.md). In development (and with
// "vite preview") Vite serves the application and sends those two paths on:
//
//   /api/v1/*  -> the BFF itself
//   /k8s/*     -> the BFF too, which passes them to the API server; or, with
//                 ATALAYA_KUBE_API, straight to the API server, prefix removed
//
// Reach the BFF of a cluster with a port-forward:
//
//   kubectl -n atalaya-system port-forward svc/atalaya-bff 8443:443
//   ATALAYA_BFF_INSECURE=1 npm run dev
//
// The proxy adds no credentials: every request carries the token the user typed
// in the sign-in screen, so authentication and RBAC work exactly as in production.
// The BFF signs its own certificate unless it is given one: pass its CA in
// ATALAYA_BFF_CA, or skip the check with ATALAYA_BFF_INSECURE=1 (a lab only).

export default defineConfig(({ mode }) => {
  const env = { ...loadEnv(mode, process.cwd(), 'ATALAYA_'), ...process.env };
  const upstream = (target: string, caFile: string | undefined, insecure: string | undefined) => {
    const ca = caFile ? readFileSync(caFile) : undefined;
    return { target, changeOrigin: true, agent: ca ? new Agent({ ca }) : undefined, secure: insecure !== '1' };
  };
  const bff = upstream(env.ATALAYA_BFF ?? 'https://127.0.0.1:8443', env.ATALAYA_BFF_CA, env.ATALAYA_BFF_INSECURE);
  const kube = env.ATALAYA_KUBE_API
    ? {
        ...upstream(env.ATALAYA_KUBE_API, env.ATALAYA_KUBE_CA, env.ATALAYA_KUBE_INSECURE),
        rewrite: (path: string) => path.replace(/^\/k8s/, ''),
      }
    : bff;
  const proxy = { '/k8s': kube, '/api/v1': bff };
  // "vite preview" serves the production build with the headers the BFF sends with it
  // (docs/bff-api.md), so that a build the content security policy would break shows here.
  const productionHeaders = {
    'Content-Security-Policy':
      "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'",
    'X-Content-Type-Options': 'nosniff',
    'Referrer-Policy': 'no-referrer',
  };

  return {
    plugins: [react()],
    build: {
      outDir: 'dist',
      sourcemap: false,
      // ECharts is the bulk of the bundle; it is loaded from our own origin, never from a CDN.
      chunkSizeWarningLimit: 950,
    },
    server: { port: Number(env.ATALAYA_PORT ?? 5173), strictPort: true, proxy },
    preview: { port: Number(env.ATALAYA_PORT ?? 4173), strictPort: true, proxy, headers: productionHeaders },
    test: {
      globals: true,
      environment: 'jsdom',
      setupFiles: ['./src/test-setup.ts'],
      css: false,
    },
  };
});
