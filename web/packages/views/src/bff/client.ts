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

// BffClient over HTTP. As with Kubernetes, the shell only supplies how a
// request reaches the BFF: through the API server, which serves it as an
// aggregated API, in the Headlamp plugin; on the same origin in the web console.

import {
  AuditPage,
  AuditParams,
  BffClient,
  BffForbiddenError,
  BffUnavailableError,
  ConversationEvent,
  Decision,
  DecisionParams,
  QueryId,
  QueryParams,
  QueryResults,
  StreamHandlers,
} from './types';

/** Performs a request against the BFF. `path` starts with /api/v1. */
export type BffFetcher = (path: string, init?: RequestInit) => Promise<Response>;

function queryString(params: object | undefined): string {
  const query = new URLSearchParams();
  for (const [key, value] of Object.entries(params ?? {})) {
    if (value !== undefined && value !== '') query.set(key, String(value));
  }
  const text = query.toString();
  return text ? `?${text}` : '';
}

async function failure(response: Response): Promise<Error> {
  let message = response.statusText || `HTTP ${response.status}`;
  try {
    const body = await response.clone().json();
    if (body && typeof body.message === 'string') message = body.message;
  } catch {
    // Plain text or empty body.
  }
  if (response.status === 401 || response.status === 403) return new BffForbiddenError(message, response.status);
  // 404 and 501: the endpoint does not exist yet. 502 to 504: the BFF is not running or not reachable.
  if ([404, 501, 502, 503, 504].includes(response.status)) return new BffUnavailableError(message, response.status);
  return new Error(message);
}

async function request(fetcher: BffFetcher, path: string, init?: RequestInit): Promise<Response> {
  let response: Response;
  try {
    response = await fetcher(path, init);
  } catch (error) {
    if ((error as Error).name === 'AbortError') throw error;
    throw new BffUnavailableError((error as Error).message);
  }
  if (!response.ok) throw await failure(response);
  return response;
}

async function json<T>(fetcher: BffFetcher, path: string, init?: RequestInit): Promise<T> {
  const response = await request(fetcher, path, init);
  const type = response.headers.get('Content-Type') ?? '';
  // A proxy that answers 200 with something else (an HTML fallback page) is not the BFF.
  if (!type.includes('json')) throw new BffUnavailableError('The BFF did not answer with JSON');
  return (await response.json()) as T;
}

/**
 * Reads a Server-Sent Events response. `fetch` is used instead of EventSource so
 * that the web console can send the user's token in the Authorization header.
 */
export async function readEventStream(
  response: Response,
  onEvent: (event: { event: string; data: string; id?: string }) => void
): Promise<void> {
  if (!response.body) throw new Error('The response cannot be read as a stream');
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';
  for (;;) {
    const { done, value } = await reader.read();
    if (done) return;
    buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, '\n');
    let end = buffer.indexOf('\n\n');
    while (end >= 0) {
      const block = buffer.slice(0, end);
      buffer = buffer.slice(end + 2);
      end = buffer.indexOf('\n\n');
      let event = 'message';
      let id: string | undefined;
      const data: string[] = [];
      for (const line of block.split('\n')) {
        if (line.startsWith(':')) continue; // comment, used as keep-alive
        const colon = line.indexOf(':');
        const field = colon < 0 ? line : line.slice(0, colon);
        const text = colon < 0 ? '' : line.slice(colon + 1).replace(/^ /, '');
        if (field === 'event') event = text;
        else if (field === 'data') data.push(text);
        else if (field === 'id') id = text;
      }
      if (data.length > 0) onEvent({ event, data: data.join('\n'), id });
    }
  }
}

function stream<T>(fetcher: BffFetcher, path: string, eventName: string, handlers: StreamHandlers<T>): () => void {
  const controller = new AbortController();
  (async () => {
    try {
      const response = await request(fetcher, path, {
        headers: { Accept: 'text/event-stream' },
        signal: controller.signal,
      });
      if (!(response.headers.get('Content-Type') ?? '').includes('text/event-stream')) {
        throw new BffUnavailableError('The BFF did not answer with an event stream');
      }
      await readEventStream(response, event => {
        if (event.event === eventName) handlers.onEvent(JSON.parse(event.data) as T);
      });
      if (!controller.signal.aborted) handlers.onError(new Error('The stream was closed'));
    } catch (error) {
      if (!controller.signal.aborted) handlers.onError(error as Error);
    }
  })();
  return () => controller.abort();
}

const sessionPath = (namespace: string, session: string) =>
  `/api/v1/namespaces/${encodeURIComponent(namespace)}/sessions/${encodeURIComponent(session)}`;

export function createHttpBffClient(fetcher: BffFetcher): BffClient {
  const post = (path: string, body: unknown) =>
    request(fetcher, path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    }).then(() => undefined);

  return {
    async conversation(namespace, session) {
      const body = await json<{ items: ConversationEvent[] }>(fetcher, `${sessionPath(namespace, session)}/events`);
      return body.items ?? [];
    },
    streamConversation(namespace, session, after, handlers) {
      return stream<ConversationEvent>(
        fetcher,
        `${sessionPath(namespace, session)}/events/stream${queryString({ after })}`,
        'event',
        handlers
      );
    },
    sendMessage(namespace, session, text) {
      return post(`${sessionPath(namespace, session)}/messages`, { text });
    },
    cancelSession(namespace, session) {
      return post(`${sessionPath(namespace, session)}/cancel`, {});
    },
    query<Q extends QueryId>(id: Q, params?: QueryParams) {
      return json<QueryResults[Q]>(fetcher, `/api/v1/queries/${id}${queryString(params)}`);
    },
    async decisions(params?: DecisionParams) {
      const body = await json<{ items: Decision[] }>(fetcher, `/api/v1/decisions${queryString(params)}`);
      return body.items ?? [];
    },
    streamDecisions(params, handlers) {
      return stream<Decision>(fetcher, `/api/v1/decisions/stream${queryString(params)}`, 'decision', handlers);
    },
    audit(params?: AuditParams) {
      return json<AuditPage>(fetcher, `/api/v1/audit${queryString(params)}`);
    },
  };
}
