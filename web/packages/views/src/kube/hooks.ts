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

import React from 'react';
import { useHost } from '../host';
import { JsonSchema, KubeClient, KubeError, KubeObject, Resource } from './types';

export type LiveState = 'loading' | 'live' | 'reconnecting' | 'error';

export interface LiveList<T> {
  items: T[];
  state: LiveState;
  error?: Error;
  reload(): void;
}

const RETRY_MS = 5000;
const MIN_WATCH_MS = 2000;

const objectKey = (object: KubeObject) => `${object.metadata.namespace ?? ''}/${object.metadata.name}`;

/** While a list cannot have a watch of its own (see `maxWatches`), it is read again this often. */
export const POLL_MS = 10_000;
/** A list nobody uses any more is kept this long, so that the next view can take it over. */
const LINGER_MS = 1500;

interface Snapshot {
  items: KubeObject[];
  state: LiveState;
  error?: Error;
}

/**
 * One list and one watch of a resource in a namespace, shared by every view that shows it.
 * Views subscribe and unsubscribe; the last one to leave stops it.
 */
interface Shared {
  key: string;
  snapshot: Snapshot;
  listeners: Set<() => void>;
  restart(): void;
  retain(): void;
  release(): void;
}

interface Slots {
  used: number;
  /** Lists waiting for a watch, in order; each is told when one is free. */
  waiting: (() => void)[];
}

const shared = new WeakMap<KubeClient, Map<string, Shared>>();
const watchSlots = new WeakMap<KubeClient, Slots>();

function slotsOf(kube: KubeClient): Slots {
  let slots = watchSlots.get(kube);
  if (!slots) {
    slots = { used: 0, waiting: [] };
    watchSlots.set(kube, slots);
  }
  return slots;
}

function sharedList(kube: KubeClient, resource: Resource, namespace: string | undefined): Shared {
  let lists = shared.get(kube);
  if (!lists) {
    lists = new Map();
    shared.set(kube, lists);
  }
  const key = `${resource.group}/${resource.version}/${resource.plural}/${namespace ?? ''}`;
  const found = lists.get(key);
  if (found) return found;

  const slots = slotsOf(kube);
  const limit = kube.maxWatches ?? Infinity;
  let objects = new Map<string, KubeObject>();
  let refs = 0;
  let run = 0;
  let stopWatch: (() => void) | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let linger: ReturnType<typeof setTimeout> | undefined;
  let hasSlot = false;

  const entry: Shared = {
    key,
    snapshot: { items: [], state: 'loading' },
    listeners: new Set(),
    restart: () => start(),
    retain() {
      refs++;
      if (linger) {
        clearTimeout(linger);
        linger = undefined;
      }
      if (refs === 1 && run === 0) start();
    },
    release() {
      refs--;
      if (refs > 0) return;
      linger = setTimeout(dispose, LINGER_MS);
    },
  };

  const publish = (next: Partial<Snapshot>) => {
    entry.snapshot = { ...entry.snapshot, items: [...objects.values()], ...next };
    for (const listener of entry.listeners) listener();
  };

  const freeSlot = () => {
    if (!hasSlot) return;
    hasSlot = false;
    slots.used--;
    // The longest waiting list takes the watch.
    slots.waiting.shift()?.();
  };
  const leaveQueue = () => {
    slots.waiting = slots.waiting.filter(waiter => waiter !== onSlotFree);
  };
  // A slot became free while this list was being read again: start over, now with a watch.
  const onSlotFree = () => start();

  const stop = () => {
    stopWatch?.();
    stopWatch = undefined;
    if (timer) clearTimeout(timer);
    timer = undefined;
  };

  const dispose = () => {
    run++;
    stop();
    freeSlot();
    leaveQueue();
    lists!.delete(key);
  };

  /** One list, then a watch from its resource version when a slot is free; otherwise list again later. */
  const start = async () => {
    const mine = ++run;
    stop();
    leaveQueue();
    const current = () => mine === run;
    const retry = () => {
      if (!current()) return;
      publish({ state: 'reconnecting' });
      timer = setTimeout(start, RETRY_MS);
    };
    try {
      const list = await kube.list<KubeObject>(resource, namespace);
      if (!current()) return;
      objects = new Map(list.items.map(item => [objectKey(item), item]));
      publish({ state: 'live', error: undefined });
      if (!hasSlot && slots.used < limit) {
        hasSlot = true;
        slots.used++;
      }
      if (!hasSlot) {
        // No watch for now: read the list again in a while, and take the first slot that frees up.
        slots.waiting.push(onSlotFree);
        timer = setTimeout(start, POLL_MS);
        return;
      }
      const watchStarted = Date.now();
      stopWatch = kube.watch<KubeObject>(resource, namespace, list.metadata?.resourceVersion, {
        onEvent(type, object) {
          if (!current()) return;
          objects = new Map(objects);
          if (type === 'DELETED') objects.delete(objectKey(object));
          else objects.set(objectKey(object), object);
          publish({});
        },
        onExpired() {
          if (!current()) return;
          // A watch that ends at once means something on the way does not stream. Listing again
          // right away would spin; waiting turns it into polling, which still keeps the view fresh.
          if (Date.now() - watchStarted < MIN_WATCH_MS) timer = setTimeout(start, RETRY_MS);
          else void start();
        },
        onError: retry,
      });
    } catch (failure) {
      if (!current()) return;
      const status = failure instanceof KubeError ? failure.status : 0;
      if (status === 401 || status === 403 || status === 404) {
        // Nothing to retry: say why, and leave the slot to others.
        freeSlot();
        publish({ state: 'error', error: failure as Error });
      } else {
        entry.snapshot = { ...entry.snapshot, error: failure as Error };
        retry();
      }
    }
  };

  lists.set(key, entry);
  return entry;
}

/**
 * Live list of a resource: one list, then a watch from its resource version.
 * When a watch ends, the list is read again and the watch resumes. An RBAC
 * denial stops it and is reported in `error`.
 *
 * Views that show the same resource in the same namespace share one list and
 * one watch. Where the client limits how many watches may be open
 * (`maxWatches`), a list beyond the limit is read again every POLL_MS until a
 * watch is free: a page never holds every connection the browser has.
 */
export function useKubeList<T extends KubeObject>(resource: Resource, namespace?: string): LiveList<T> {
  const { kube } = useHost();
  const entry = React.useMemo(() => sharedList(kube, resource, namespace), [kube, resource, namespace]);
  const [snapshot, setSnapshot] = React.useState<Snapshot>(entry.snapshot);

  React.useEffect(() => {
    const listener = () => setSnapshot(entry.snapshot);
    entry.listeners.add(listener);
    entry.retain();
    // What arrived between the render and this effect.
    setSnapshot(entry.snapshot);
    return () => {
      entry.listeners.delete(listener);
      entry.release();
    };
  }, [entry]);

  const reload = React.useCallback(() => entry.restart(), [entry]);
  return { items: snapshot.items as T[], state: snapshot.state, error: snapshot.error, reload };
}

export interface Loaded<T> {
  data?: T;
  error?: Error;
  loading: boolean;
}

/** OpenAPI schema of a kind, read from the API server. */
export function useKubeSchema(resource: Resource, enabled = true): Loaded<JsonSchema> {
  const { kube } = useHost();
  const [result, setResult] = React.useState<Loaded<JsonSchema>>({ loading: enabled });
  React.useEffect(() => {
    if (!enabled) return;
    let stopped = false;
    setResult({ loading: true });
    kube.schema(resource).then(
      data => !stopped && setResult({ data, loading: false }),
      error => !stopped && setResult({ error, loading: false })
    );
    return () => {
      stopped = true;
    };
  }, [kube, resource, enabled]);
  return result;
}

// Access reviews are cached per client: many cards on one page ask the same question.
const reviews = new WeakMap<object, Map<string, Promise<boolean>>>();

/** One SelfSubjectAccessReview per question and client, shared by everything that asks it. */
export function cachedCanI(kube: KubeClient, verb: string, resource: Resource, namespace?: string): Promise<boolean> {
  let cache = reviews.get(kube);
  if (!cache) {
    cache = new Map();
    reviews.set(kube, cache);
  }
  const key = `${verb}/${resource.group}/${resource.plural}/${namespace ?? ''}`;
  let pending = cache.get(key);
  if (!pending) {
    // If the review itself fails, do not block the action: the API server has the last word.
    pending = kube.canI(verb, resource, namespace).catch(() => true);
    cache.set(key, pending);
  }
  return pending;
}

/** Whether the user may do `verb` on the resource. `undefined` while it is not known. */
export function useCanI(verb: string, resource: Resource, namespace?: string): boolean | undefined {
  const { kube } = useHost();
  const [allowed, setAllowed] = React.useState<boolean>();
  React.useEffect(() => {
    let stopped = false;
    setAllowed(undefined);
    void cachedCanI(kube, verb, resource, namespace).then(value => !stopped && setAllowed(value));
    return () => {
      stopped = true;
    };
  }, [kube, verb, resource, namespace]);
  return allowed;
}

/**
 * Turns an error from the Kubernetes API into a sentence for the user. RBAC
 * denials are explained, never swallowed: the console acts with the user's
 * credentials and says so when they are not enough.
 */
export function explainKubeError(error: Error, action: string): { title: string; detail: string } {
  if (error instanceof KubeError) {
    if (error.status === 403) {
      return {
        title: `Your account is not allowed to ${action}`,
        detail: `Kubernetes RBAC denied the request. Ask a cluster administrator for access. Server message: ${error.message}`,
      };
    }
    if (error.status === 401) {
      return { title: 'Your session is not valid', detail: 'The token was rejected or has expired. Sign in again.' };
    }
    if (error.status === 404) {
      return {
        title: `Could not ${action}`,
        detail: `The API server does not know this resource. Are the Atalaya CRDs installed? Server message: ${error.message}`,
      };
    }
    if (error.status === 409) {
      return { title: `Could not ${action}`, detail: `It conflicts with the current state: ${error.message}` };
    }
    if (error.status === 422 || error.status === 400) {
      return { title: `Could not ${action}`, detail: `The API server rejected it as invalid: ${error.message}` };
    }
  }
  return { title: `Could not ${action}`, detail: error.message };
}
