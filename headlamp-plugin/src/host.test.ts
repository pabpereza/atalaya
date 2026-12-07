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

import { aggregatedPath, bffFetcher, clusterFromPath, headlampPath, kubeFetcher, viewPath } from './host';

describe('paths', () => {
  it('reads the cluster from the route', () => {
    expect(clusterFromPath('/c/main/atalaya/sessions')).toBe('main');
    expect(clusterFromPath('/base/c/my%20lab/atalaya')).toBe('my lab');
    expect(clusterFromPath('/settings')).toBeNull();
  });

  it('maps Headlamp locations to view paths and back', () => {
    expect(viewPath('/c/main/atalaya')).toBe('/');
    expect(viewPath('/c/main/atalaya/sessions/team-sre/s1')).toBe('/sessions/team-sre/s1');
    expect(headlampPath('main', '/')).toBe('/c/main/atalaya');
    expect(headlampPath('main', '/agents/team-sre/a1')).toBe('/c/main/atalaya/agents/team-sre/a1');
  });
});

describe('the BFF as an aggregated API', () => {
  it('keeps the paths of the contract after the base path', () => {
    expect(aggregatedPath('/api/v1/namespaces/team-sre/sessions/s1/events')).toBe(
      '/apis/console.atalaya.dev/v1alpha1/namespaces/team-sre/sessions/s1/events'
    );
    expect(aggregatedPath('/api/v1/namespaces/team-sre/sessions/s1/messages')).toBe(
      '/apis/console.atalaya.dev/v1alpha1/namespaces/team-sre/sessions/s1/messages'
    );
    expect(aggregatedPath('/api/v1/queries/network.flows?namespace=team-sre&range=1h')).toBe(
      '/apis/console.atalaya.dev/v1alpha1/queries/network.flows?namespace=team-sre&range=1h'
    );
    expect(aggregatedPath('/api/v1/decisions?limit=100')).toBe('/apis/console.atalaya.dev/v1alpha1/decisions?limit=100');
  });

  it('asks for the event streams as watches, which the API server keeps open', () => {
    expect(aggregatedPath('/api/v1/namespaces/team-sre/sessions/s1/events/stream?after=7')).toBe(
      '/apis/console.atalaya.dev/v1alpha1/namespaces/team-sre/sessionevents?watch=true&session=s1&after=7'
    );
    expect(aggregatedPath('/api/v1/namespaces/team-sre/sessions/s1/events/stream')).toBe(
      '/apis/console.atalaya.dev/v1alpha1/namespaces/team-sre/sessionevents?watch=true&session=s1'
    );
    expect(aggregatedPath('/api/v1/decisions/stream?kind=tool&namespace=team-sre')).toBe(
      '/apis/console.atalaya.dev/v1alpha1/decisions?watch=true&kind=tool&namespace=team-sre'
    );
    expect(aggregatedPath('/api/v1/decisions/stream')).toBe('/apis/console.atalaya.dev/v1alpha1/decisions?watch=true');
  });
});

describe('fetchers', () => {
  it('reach the API server and the BFF through Headlamp, with the user session', async () => {
    const calls: { url: string; init: RequestInit }[] = [];
    const fake = (async (url: string, init: RequestInit) => {
      calls.push({ url, init });
      return new Response('{}');
    }) as unknown as typeof fetch;

    await kubeFetcher('main', fake)('/apis/agents.tfg.dev/v1alpha1/agents', { method: 'GET' });
    await bffFetcher('main', fake)('/api/v1/audit?limit=5');

    expect(calls.map(c => c.url)).toEqual([
      '/clusters/main/apis/agents.tfg.dev/v1alpha1/agents',
      '/clusters/main/apis/console.atalaya.dev/v1alpha1/audit?limit=5',
    ]);
    expect(calls.every(c => c.init.credentials === 'include')).toBe(true);
    expect(calls[0].init.method).toBe('GET');
  });
});
