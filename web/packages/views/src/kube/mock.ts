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

// In-memory KubeClient for development and tests. It behaves like the API
// server where the views depend on it: resource versions, watches, merge
// patches, immutable approval decisions and RBAC denials.

import {
  JsonSchema,
  KubeClient,
  KubeError,
  KubeList,
  KubeObject,
  Resource,
  WatchEventType,
  WatchHandlers,
} from './types';

type Stored = KubeObject<Record<string, unknown>, Record<string, unknown>>;

interface Watcher {
  resource: Resource;
  namespace?: string;
  handlers: WatchHandlers<Stored>;
}

function mergePatch(target: unknown, patch: unknown): unknown {
  if (patch === null || typeof patch !== 'object' || Array.isArray(patch)) return patch;
  const base: Record<string, unknown> =
    target && typeof target === 'object' && !Array.isArray(target) ? { ...(target as Record<string, unknown>) } : {};
  for (const [key, value] of Object.entries(patch as Record<string, unknown>)) {
    if (value === null) delete base[key];
    else base[key] = mergePatch(base[key], value);
  }
  return base;
}

export interface MockKubeClient extends KubeClient {
  /** Adds or replaces an object and notifies the watchers, as a controller would. */
  put(resource: Resource, object: KubeObject<unknown, unknown>): void;
  /** Makes a verb on a resource fail with 403, to exercise the RBAC messages. */
  forbid(verb: string, resource: Resource): void;
  /** Sets the schema `schema()` returns for a resource. */
  setSchema(resource: Resource, schema: JsonSchema): void;
}

export function createMockKubeClient(): MockKubeClient {
  const store = new Map<string, Map<string, Stored>>();
  const watchers = new Set<Watcher>();
  const forbidden = new Set<string>();
  const schemas = new Map<string, JsonSchema>();
  let version = 1;

  const bucket = (resource: Resource) => {
    let found = store.get(resource.plural);
    if (!found) {
      found = new Map();
      store.set(resource.plural, found);
    }
    return found;
  };
  const key = (namespace: string | undefined, name: string) => `${namespace ?? ''}/${name}`;
  const check = (verb: string, resource: Resource, namespace?: string) => {
    if (forbidden.has(`${verb}/${resource.plural}`)) {
      const where = namespace ? ` in the namespace "${namespace}"` : ' at the cluster scope';
      throw new KubeError(
        403,
        `${resource.plural}.${resource.group} is forbidden: User "mock-user" cannot ${verb} resource "${resource.plural}" in API group "${resource.group}"${where}`,
        'Forbidden'
      );
    }
  };
  const notify = (type: WatchEventType, resource: Resource, object: Stored) => {
    for (const watcher of watchers) {
      if (watcher.resource.plural !== resource.plural) continue;
      if (watcher.namespace && watcher.namespace !== object.metadata.namespace) continue;
      watcher.handlers.onEvent(type, structuredClone(object));
    }
  };
  const save = (resource: Resource, object: Stored) => {
    const objects = bucket(resource);
    const id = key(object.metadata.namespace, object.metadata.name);
    const existed = objects.has(id);
    object.metadata.resourceVersion = String(++version);
    objects.set(id, object);
    notify(existed ? 'MODIFIED' : 'ADDED', resource, object);
    return object;
  };

  return {
    put(resource, object) {
      const copy = structuredClone(object) as Stored;
      copy.apiVersion ??= `${resource.group}/${resource.version}`;
      copy.kind ??= resource.kind;
      copy.metadata.creationTimestamp ??= new Date().toISOString();
      save(resource, copy);
    },
    forbid(verb, resource) {
      forbidden.add(`${verb}/${resource.plural}`);
    },
    setSchema(resource, schema) {
      schemas.set(resource.plural, schema);
    },
    async list<T>(resource: Resource, namespace?: string) {
      check('list', resource, namespace);
      const items = [...bucket(resource).values()].filter(o => !namespace || o.metadata.namespace === namespace);
      return structuredClone({ metadata: { resourceVersion: String(version) }, items }) as unknown as KubeList<T>;
    },
    async get<T>(resource: Resource, namespace: string | undefined, name: string) {
      check('get', resource, namespace);
      const found = bucket(resource).get(key(namespace, name));
      if (!found) throw new KubeError(404, `${resource.plural} "${name}" not found`, 'NotFound');
      return structuredClone(found) as unknown as T;
    },
    async create<T>(resource: Resource, namespace: string | undefined, body: unknown) {
      check('create', resource, namespace);
      const object = structuredClone(body) as Stored;
      object.metadata = { ...object.metadata, namespace: resource.namespaced ? namespace : undefined };
      if (!object.metadata.name && object.metadata.generateName) {
        object.metadata.name = object.metadata.generateName + Math.random().toString(36).slice(2, 7);
      }
      if (!object.metadata.name) throw new KubeError(422, 'metadata.name: Required value', 'Invalid');
      if (bucket(resource).has(key(object.metadata.namespace, object.metadata.name))) {
        throw new KubeError(409, `${resource.plural} "${object.metadata.name}" already exists`, 'AlreadyExists');
      }
      object.metadata.creationTimestamp = new Date().toISOString();
      return structuredClone(save(resource, object)) as unknown as T;
    },
    async patch<T>(resource: Resource, namespace: string | undefined, name: string, patch: unknown) {
      check('patch', resource, namespace);
      const found = bucket(resource).get(key(namespace, name));
      if (!found) throw new KubeError(404, `${resource.plural} "${name}" not found`, 'NotFound');
      const next = mergePatch(found, patch) as Stored;
      if (resource.plural === 'toolapprovals') {
        const before = found.spec.decision;
        if (before && before !== next.spec.decision) {
          throw new KubeError(422, 'spec.decision: Invalid value: the decision cannot change once set', 'Invalid');
        }
        if (next.spec.decision) next.status = { ...next.status, phase: next.spec.decision, decidedAt: new Date().toISOString() };
      }
      if (resource.plural === 'agentsessions') {
        // As the API server and the operator do: a cancellation cannot be taken back, and it ends the session.
        if (found.spec.cancelRequested === true && next.spec.cancelRequested !== true) {
          throw new KubeError(422, 'spec.cancelRequested: Invalid value: a cancellation cannot be taken back', 'Invalid');
        }
        const ended = ['Completed', 'Failed', 'Cancelled'].includes(String(next.status?.phase));
        if (next.spec.cancelRequested === true && !ended) {
          next.status = { ...next.status, phase: 'Cancelled', completedAt: new Date().toISOString(), pendingApprovals: [] };
        }
      }
      return structuredClone(save(resource, next)) as unknown as T;
    },
    async remove(resource: Resource, namespace: string | undefined, name: string) {
      check('delete', resource, namespace);
      const objects = bucket(resource);
      const found = objects.get(key(namespace, name));
      if (!found) throw new KubeError(404, `${resource.plural} "${name}" not found`, 'NotFound');
      objects.delete(key(namespace, name));
      notify('DELETED', resource, found);
    },
    watch<T>(
      resource: Resource,
      namespace: string | undefined,
      _resourceVersion: string | undefined,
      handlers: WatchHandlers<T>
    ) {
      const watcher: Watcher = { resource, namespace, handlers: handlers as unknown as WatchHandlers<Stored> };
      watchers.add(watcher);
      return () => {
        watchers.delete(watcher);
      };
    },
    async schema(resource: Resource) {
      const found = schemas.get(resource.plural);
      if (!found) throw new KubeError(404, `No schema for ${resource.kind}`, 'NotFound');
      return found;
    },
    async canI(verb: string, resource: Resource) {
      return !forbidden.has(`${verb}/${resource.plural}`);
    },
  };
}
