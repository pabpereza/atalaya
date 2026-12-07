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

// KubeClient over HTTP. The shell only supplies how a request reaches the API
// server (base path and credentials); list, watch and schema logic live here.

import {
  JsonSchema,
  KubeClient,
  KubeError,
  KubeList,
  Resource,
  WatchEventType,
  WatchHandlers,
} from './types';

/** Performs a request against the Kubernetes API. `path` starts with /api, /apis or /openapi. */
export type KubeFetcher = (path: string, init?: RequestInit) => Promise<Response>;

export function resourcePath(resource: Resource, namespace?: string, name?: string): string {
  const root = resource.group ? `/apis/${resource.group}/${resource.version}` : `/api/${resource.version}`;
  const ns = resource.namespaced && namespace ? `/namespaces/${encodeURIComponent(namespace)}` : '';
  const tail = name ? `/${encodeURIComponent(name)}` : '';
  return `${root}${ns}/${resource.plural}${tail}`;
}

async function toError(response: Response): Promise<KubeError> {
  let message = response.statusText || `HTTP ${response.status}`;
  let reason: string | undefined;
  try {
    const body = await response.json();
    if (body && typeof body.message === 'string') message = body.message;
    if (body && typeof body.reason === 'string') reason = body.reason;
  } catch {
    // Not a Status object; keep the HTTP status text.
  }
  return new KubeError(response.status, message, reason);
}

async function json<T>(fetcher: KubeFetcher, path: string, init?: RequestInit): Promise<T> {
  const response = await fetcher(path, init);
  if (!response.ok) throw await toError(response);
  return (await response.json()) as T;
}

/** Resolves `$ref` and single-element `allOf` against the document's schemas. */
export function resolveSchema(node: JsonSchema, schemas: Record<string, JsonSchema>, depth = 0): JsonSchema {
  if (depth > 24) return node;
  let current = node;
  if (current.$ref) {
    const target = schemas[current.$ref.replace('#/components/schemas/', '')];
    current = target ? { ...target, ...current, $ref: undefined } : current;
  }
  if (current.allOf && current.allOf.length === 1) {
    const { allOf, ...rest } = current;
    current = { ...resolveSchema(allOf[0], schemas, depth + 1), ...rest };
  }
  const out: JsonSchema = { ...current };
  if (current.properties) {
    out.properties = {};
    for (const [key, value] of Object.entries(current.properties)) {
      out.properties[key] = resolveSchema(value, schemas, depth + 1);
    }
  }
  if (current.items) out.items = resolveSchema(current.items, schemas, depth + 1);
  if (current.additionalProperties && typeof current.additionalProperties === 'object') {
    out.additionalProperties = resolveSchema(current.additionalProperties, schemas, depth + 1);
  }
  return out;
}

function schemaKey(resource: Resource): string {
  // agents.tfg.dev + v1alpha1 + Agent -> dev.tfg.agents.v1alpha1.Agent
  return [...resource.group.split('.').reverse(), resource.version, resource.kind].join('.');
}

export function createHttpKubeClient(fetcher: KubeFetcher, options: { maxWatches?: number } = {}): KubeClient {
  const schemaCache = new Map<string, Promise<JsonSchema>>();

  return {
    maxWatches: options.maxWatches,
    list<T>(resource: Resource, namespace?: string) {
      return json<KubeList<T>>(fetcher, resourcePath(resource, namespace));
    },
    get<T>(resource: Resource, namespace: string | undefined, name: string) {
      return json<T>(fetcher, resourcePath(resource, namespace, name));
    },
    create<T>(resource: Resource, namespace: string | undefined, body: unknown) {
      return json<T>(fetcher, resourcePath(resource, namespace), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
    },
    patch<T>(resource: Resource, namespace: string | undefined, name: string, patch: unknown) {
      return json<T>(fetcher, resourcePath(resource, namespace, name), {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/merge-patch+json' },
        body: JSON.stringify(patch),
      });
    },
    async remove(resource: Resource, namespace: string | undefined, name: string) {
      const response = await fetcher(resourcePath(resource, namespace, name), { method: 'DELETE' });
      if (!response.ok) throw await toError(response);
    },
    watch<T>(
      resource: Resource,
      namespace: string | undefined,
      resourceVersion: string | undefined,
      handlers: WatchHandlers<T>
    ) {
      const controller = new AbortController();
      const query = new URLSearchParams({ watch: 'true', allowWatchBookmarks: 'true' });
      if (resourceVersion) query.set('resourceVersion', resourceVersion);
      const path = `${resourcePath(resource, namespace)}?${query}`;

      (async () => {
        try {
          const response = await fetcher(path, { signal: controller.signal });
          if (response.status === 410) return handlers.onExpired();
          if (!response.ok) throw await toError(response);
          if (!response.body) throw new Error('The response cannot be read as a stream');
          const reader = response.body.getReader();
          const decoder = new TextDecoder();
          let buffer = '';
          for (;;) {
            const { done, value } = await reader.read();
            if (done) break;
            buffer += decoder.decode(value, { stream: true });
            let newline = buffer.indexOf('\n');
            while (newline >= 0) {
              const line = buffer.slice(0, newline).trim();
              buffer = buffer.slice(newline + 1);
              newline = buffer.indexOf('\n');
              if (!line) continue;
              const event = JSON.parse(line) as { type: string; object: T & { code?: number } };
              if (event.type === 'ERROR') {
                // 410 Gone: the version is too old to resume from.
                return handlers.onExpired();
              }
              if (event.type === 'BOOKMARK') continue;
              handlers.onEvent(event.type as WatchEventType, event.object);
            }
          }
          // The server closes watches periodically; the caller lists again and resumes.
          if (!controller.signal.aborted) handlers.onExpired();
        } catch (error) {
          if (!controller.signal.aborted) handlers.onError(error as Error);
        }
      })();

      return () => controller.abort();
    },
    schema(resource: Resource) {
      const key = schemaKey(resource);
      let pending = schemaCache.get(key);
      if (!pending) {
        pending = json<{ components?: { schemas?: Record<string, JsonSchema> } }>(
          fetcher,
          `/openapi/v3/apis/${resource.group}/${resource.version}`
        ).then(document => {
          const schemas = document.components?.schemas ?? {};
          const found = schemas[key];
          if (!found) throw new KubeError(404, `The API server does not publish a schema for ${resource.kind}`);
          return resolveSchema(found, schemas);
        });
        pending.catch(() => schemaCache.delete(key));
        schemaCache.set(key, pending);
      }
      return pending;
    },
    async canI(verb: string, resource: Resource, namespace?: string) {
      const review = await json<{ status?: { allowed?: boolean } }>(
        fetcher,
        '/apis/authorization.k8s.io/v1/selfsubjectaccessreviews',
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            apiVersion: 'authorization.k8s.io/v1',
            kind: 'SelfSubjectAccessReview',
            spec: {
              resourceAttributes: { group: resource.group, resource: resource.plural, verb, namespace },
            },
          }),
        }
      );
      return review.status?.allowed === true;
    },
  };
}
