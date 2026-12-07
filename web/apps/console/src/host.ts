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

import {
  createHttpBffClient,
  createHttpKubeClient,
  createMockBffClient,
  createMockKubeClient,
  Host,
  seedDemoCluster,
} from '@atalaya/views';

/** Path the Kubernetes API is proxied on, next to the BFF's own /api/v1 (docs/bff-api.md). */
export const KUBE_PREFIX = '/k8s';

type Navigation = Pick<Host, 'navigate' | 'href'>;

/** Everything of a Host but the theme, which changes without the clients having to. */
export type ThemelessHost = Omit<Host, 'theme'>;

export const hashNavigation: Navigation = {
  navigate: path => {
    window.location.hash = path;
  },
  href: path => `#${path}`,
};

/**
 * Host over HTTP: both APIs on the console's own origin, every request with the
 * user's token. `onUnauthorized` runs when the API server stops accepting it.
 */
export function createHttpHost(options: {
  token: string;
  onUnauthorized(): void;
  simulateBff?: boolean;
  fetcher?: typeof fetch;
}): ThemelessHost {
  const fetcher = options.fetcher ?? ((input, init) => fetch(input, init));
  const authorized = async (url: string, init: RequestInit = {}) => {
    const headers = new Headers(init.headers);
    headers.set('Authorization', `Bearer ${options.token}`);
    return fetcher(url, { ...init, headers, credentials: 'omit' });
  };
  return {
    // Served over HTTP/1.1 the browser opens at most six connections to the console, and every watch
    // holds one: the views keep to three watches, and refresh what is beyond them by listing again.
    kube: createHttpKubeClient(
      async (path, init) => {
        const response = await authorized(KUBE_PREFIX + path, init);
        if (response.status === 401) options.onUnauthorized();
        return response;
      },
      { maxWatches: 3 }
    ),
    bff: options.simulateBff ? createMockBffClient() : createHttpBffClient((path, init) => authorized(path, init)),
    ...hashNavigation,
    simulated: options.simulateBff ? 'bff' : undefined,
  };
}

/** Host over simulated clients: the console without a cluster, for demos and development. */
export function createSimulatedHost(): ThemelessHost {
  const kube = createMockKubeClient();
  seedDemoCluster(kube);
  return { kube, bff: createMockBffClient(), ...hashNavigation, simulated: 'all' };
}
