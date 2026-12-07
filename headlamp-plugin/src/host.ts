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

// How the shared views reach the cluster from inside Headlamp. Headlamp's backend
// proxies /clusters/<name>/... to that cluster's API server with the signed-in
// user's credentials, so every request below runs under the user's RBAC.

import { BffFetcher, KubeFetcher } from './views';

/** Where the views are mounted under Headlamp's cluster routes: /c/<cluster>/atalaya/... */
export const ROUTE_PREFIX = '/atalaya';

/**
 * The BFF, served by the API server as an aggregated API of the cluster.
 * The API server authenticates the user, checks RBAC on this group and passes the
 * request to the BFF with the user's identity; through the service proxy, which
 * the plugin used before, the BFF could not tell who was asking.
 */
export const BFF_AGGREGATED_API = '/apis/console.atalaya.dev/v1alpha1';

/** Base path of the BFF's API as the shared views name it (docs/bff-api.md). */
const BFF_BASE_PATH = '/api/v1';

/**
 * The path of a BFF call under the aggregated API. Paths are the same after the
 * base path, except for the event streams: through the API server only a watch may
 * stay open for longer than a minute, so they are asked for as watches.
 *
 *   /api/v1/namespaces/ns/sessions/s1/events/stream?after=7
 *     -> .../namespaces/ns/sessionevents?watch=true&session=s1&after=7
 *   /api/v1/decisions/stream?kind=tool
 *     -> .../decisions?watch=true&kind=tool
 */
export function aggregatedPath(path: string): string {
  const rest = path.startsWith(BFF_BASE_PATH) ? path.slice(BFF_BASE_PATH.length) : path;
  const mark = rest.indexOf('?');
  const pathname = mark < 0 ? rest : rest.slice(0, mark);
  const query = mark < 0 ? '' : rest.slice(mark + 1);
  const watch = (target: string, extra: string) =>
    `${BFF_AGGREGATED_API}${target}?watch=true${extra}${query ? `&${query}` : ''}`;

  const events = pathname.match(/^\/namespaces\/([^/]+)\/sessions\/([^/]+)\/events\/stream$/);
  if (events) return watch(`/namespaces/${events[1]}/sessionevents`, `&session=${events[2]}`);
  if (pathname === '/decisions/stream') return watch('/decisions', '');
  return `${BFF_AGGREGATED_API}${rest}`;
}

/**
 * Cluster of the current page. getCluster() is in the plugin typings but is not
 * provided at runtime by Headlamp 0.46 (finding of P5), so it is read from the
 * route: /c/<cluster>/...
 */
export function clusterFromPath(pathname: string): string | null {
  const match = pathname.match(/\/c\/([^/]+)/);
  return match ? decodeURIComponent(match[1]) : null;
}

/** The view path inside a Headlamp location: /c/main/atalaya/sessions/ns/s1 -> /sessions/ns/s1 */
export function viewPath(pathname: string): string {
  const index = pathname.indexOf(ROUTE_PREFIX);
  if (index < 0) return '/';
  return pathname.slice(index + ROUTE_PREFIX.length) || '/';
}

/** The Headlamp location of a view path, for the given cluster. */
export function headlampPath(cluster: string, path: string): string {
  const suffix = path === '/' ? '' : path;
  return `/c/${encodeURIComponent(cluster)}${ROUTE_PREFIX}${suffix}`;
}

/** Base URL of Headlamp's backend: empty at the root, or the configured base path. */
export function backendBase(): string {
  const base = (window as { headlampBaseUrl?: string }).headlampBaseUrl ?? '';
  return base === '/' || base === '.' || base === './' ? '' : base.replace(/\/$/, '');
}

function clusterFetcher(cluster: string, prefix: string, fetcher: typeof fetch): KubeFetcher {
  return (path, init) =>
    fetcher(`${backendBase()}/clusters/${encodeURIComponent(cluster)}${prefix}${path}`, {
      ...init,
      // Headlamp keeps the user's token in a session cookie the plugin cannot read.
      credentials: 'include',
    });
}

export function kubeFetcher(cluster: string, fetcher: typeof fetch = (i, o) => fetch(i, o)): KubeFetcher {
  return clusterFetcher(cluster, '', fetcher);
}

export function bffFetcher(cluster: string, fetcher: typeof fetch = (i, o) => fetch(i, o)): BffFetcher {
  const throughCluster = clusterFetcher(cluster, '', fetcher);
  return (path, init) => throughCluster(aggregatedPath(path), init);
}
