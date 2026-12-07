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

import { createHttpKubeClient, resolveSchema, resourcePath } from './client';
import { KubeError, RESOURCES } from './types';

const jsonResponse = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

function streamResponse(chunks: string[]): Response {
  const encoder = new TextEncoder();
  return new Response(
    new ReadableStream({
      start(controller) {
        for (const chunk of chunks) controller.enqueue(encoder.encode(chunk));
        controller.close();
      },
    })
  );
}

describe('resourcePath', () => {
  it('builds the paths of namespaced, cluster-scoped and core resources', () => {
    expect(resourcePath(RESOURCES.sessions, 'team-sre')).toBe('/apis/agents.tfg.dev/v1alpha1/namespaces/team-sre/agentsessions');
    expect(resourcePath(RESOURCES.sessions)).toBe('/apis/agents.tfg.dev/v1alpha1/agentsessions');
    expect(resourcePath(RESOURCES.approvals, 'team-sre', 'a1')).toBe(
      '/apis/agents.tfg.dev/v1alpha1/namespaces/team-sre/toolapprovals/a1'
    );
    // A namespace is ignored for cluster-scoped kinds.
    expect(resourcePath(RESOURCES.connectors, 'team-sre', 'c1')).toBe('/apis/agents.tfg.dev/v1alpha1/connectors/c1');
    expect(resourcePath(RESOURCES.namespaces)).toBe('/api/v1/namespaces');
  });
});

describe('HTTP Kubernetes client', () => {
  it('turns a Status response into a KubeError with the server message', async () => {
    const kube = createHttpKubeClient(async () =>
      jsonResponse({ kind: 'Status', reason: 'Forbidden', message: 'agents.agents.tfg.dev is forbidden' }, 403)
    );
    const error = await kube.list(RESOURCES.agents).catch(e => e);
    expect(error).toBeInstanceOf(KubeError);
    expect(error).toMatchObject({ status: 403, reason: 'Forbidden', message: 'agents.agents.tfg.dev is forbidden' });
  });

  it('sends approvals as a JSON merge patch', async () => {
    const fetcher = vi.fn(async (_path: string, _init?: RequestInit) => jsonResponse({}));
    await createHttpKubeClient(fetcher).patch(RESOURCES.approvals, 'team-sre', 'a1', { spec: { decision: 'Approved' } });
    expect(fetcher).toHaveBeenCalledWith('/apis/agents.tfg.dev/v1alpha1/namespaces/team-sre/toolapprovals/a1', {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/merge-patch+json' },
      body: '{"spec":{"decision":"Approved"}}',
    });
  });

  it('reads watch events across chunk boundaries and skips bookmarks', async () => {
    const lines = [
      JSON.stringify({ type: 'ADDED', object: { metadata: { name: 'a' } } }),
      JSON.stringify({ type: 'BOOKMARK', object: { metadata: { resourceVersion: '9' } } }),
      JSON.stringify({ type: 'DELETED', object: { metadata: { name: 'a' } } }),
    ].join('\n');
    const fetcher = vi.fn(async (_path: string, _init?: RequestInit) => streamResponse([lines.slice(0, 25), lines.slice(25) + '\n']));
    const events: string[] = [];
    const expired = new Promise<void>(resolve => {
      createHttpKubeClient(fetcher).watch<{ metadata: { name: string } }>(RESOURCES.sessions, 'team-sre', '7', {
        onEvent: (type, object) => events.push(`${type} ${object.metadata.name}`),
        onExpired: resolve,
        onError: error => {
          throw error;
        },
      });
    });
    await expired; // the server closed the watch: the caller lists again
    expect(events).toEqual(['ADDED a', 'DELETED a']);
    expect(fetcher.mock.calls[0][0]).toBe(
      '/apis/agents.tfg.dev/v1alpha1/namespaces/team-sre/agentsessions?watch=true&allowWatchBookmarks=true&resourceVersion=7'
    );
  });

  it('asks to list again when the resource version is too old', async () => {
    const kube = createHttpKubeClient(async () =>
      streamResponse([JSON.stringify({ type: 'ERROR', object: { code: 410, reason: 'Expired' } }) + '\n'])
    );
    await new Promise<void>((resolve, reject) => {
      kube.watch(RESOURCES.sessions, undefined, '1', { onEvent: () => reject(new Error('no event expected')), onExpired: resolve, onError: reject });
    });
  });

  it('reads the schema of a kind from the OpenAPI document, resolving references', async () => {
    const fetcher = vi.fn(async (_path: string, _init?: RequestInit) =>
      jsonResponse({
        components: {
          schemas: {
            'dev.tfg.agents.v1alpha1.Agent': {
              type: 'object',
              properties: {
                metadata: { allOf: [{ $ref: '#/components/schemas/Meta' }], description: 'Standard metadata' },
                spec: { type: 'object', required: ['image'], properties: { image: { type: 'string' } } },
              },
            },
            Meta: { type: 'object', properties: { name: { type: 'string' } } },
          },
        },
      })
    );
    const kube = createHttpKubeClient(fetcher);
    const schema = await kube.schema(RESOURCES.agents);
    expect(schema.properties?.spec.required).toEqual(['image']);
    expect(schema.properties?.metadata.properties?.name.type).toBe('string');
    await kube.schema(RESOURCES.agents);
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(fetcher).toHaveBeenCalledWith('/openapi/v3/apis/agents.tfg.dev/v1alpha1', undefined);
  });

  it('does not loop on self-referencing schemas', () => {
    const schemas = { Node: { type: 'object', properties: { next: { $ref: '#/components/schemas/Node' } } } };
    expect(resolveSchema({ $ref: '#/components/schemas/Node' }, schemas).type).toBe('object');
  });
});
