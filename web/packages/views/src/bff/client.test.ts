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

import { createHttpBffClient, readEventStream } from './client';
import { BffForbiddenError, BffUnavailableError, ConversationEvent } from './types';

const jsonResponse = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

function eventStream(chunks: string[]): Response {
  const encoder = new TextEncoder();
  return new Response(
    new ReadableStream({
      start(controller) {
        for (const chunk of chunks) controller.enqueue(encoder.encode(chunk));
        controller.close();
      },
    }),
    { headers: { 'Content-Type': 'text/event-stream' } }
  );
}

describe('HTTP BFF client', () => {
  it('names a predefined query and its parameters; it never sends a query language', async () => {
    const fetcher = vi.fn(async (_path: string, _init?: RequestInit) => jsonResponse({ items: [] }));
    await createHttpBffClient(fetcher).query('security.denials.by-agent', { namespace: 'team-sre', range: '6h', agent: undefined });
    expect(fetcher).toHaveBeenCalledWith('/api/v1/queries/security.denials.by-agent?namespace=team-sre&range=6h', undefined);
  });

  it.each([404, 501, 502, 503])('reports %i as "not served yet"', async status => {
    const bff = createHttpBffClient(async () => new Response('nope', { status }));
    await expect(bff.audit()).rejects.toBeInstanceOf(BffUnavailableError);
  });

  it('reports a network failure and a non-JSON answer as unavailable', async () => {
    await expect(
      createHttpBffClient(async () => {
        throw new TypeError('Failed to fetch');
      }).decisions()
    ).rejects.toBeInstanceOf(BffUnavailableError);
    const html = new Response('<html></html>', { status: 200, headers: { 'Content-Type': 'text/html' } });
    await expect(createHttpBffClient(async () => html).decisions()).rejects.toBeInstanceOf(BffUnavailableError);
  });

  it('reports 403 as forbidden, with the server message', async () => {
    const bff = createHttpBffClient(async () => jsonResponse({ message: 'services "atalaya-bff" is forbidden' }, 403));
    const error = await bff.conversation('team-sre', 's1').catch(e => e);
    expect(error).toBeInstanceOf(BffForbiddenError);
    expect(error.message).toBe('services "atalaya-bff" is forbidden');
  });

  it('posts a message to the session', async () => {
    const fetcher = vi.fn(async (_path: string, _init?: RequestInit) => new Response(null, { status: 202 }));
    await createHttpBffClient(fetcher).sendMessage('team-sre', 's 1', 'hello');
    expect(fetcher).toHaveBeenCalledWith('/api/v1/namespaces/team-sre/sessions/s%201/messages', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{"text":"hello"}',
    });
  });

  it('streams conversation events, resuming after the last one seen', async () => {
    const event: ConversationEvent = { id: 'e2', time: '2026-11-11T10:00:00Z', type: 'message', role: 'agent', text: 'hi' };
    const fetcher = vi.fn(async (_path: string, _init?: RequestInit) =>
      eventStream([': keep-alive\n\n', `event: event\nid: e2\ndata: ${JSON.stringify(event)}\n\n`, 'event: other\ndata: {}\n\n'])
    );
    const received: ConversationEvent[] = [];
    await new Promise<void>(resolve => {
      createHttpBffClient(fetcher).streamConversation('team-sre', 's1', 'e1', {
        onEvent: e => received.push(e),
        onError: () => resolve(), // the stream ended
      });
    });
    expect(received).toEqual([event]);
    expect(fetcher.mock.calls[0][0]).toBe('/api/v1/namespaces/team-sre/sessions/s1/events/stream?after=e1');
  });
});

describe('readEventStream', () => {
  it('parses events split across chunks, multi-line data and CRLF', async () => {
    const events: { event: string; data: string; id?: string }[] = [];
    await readEventStream(eventStream(['event: a\r\ndata: one\r\n', 'data: two\r\n\r\nid: 7\nda', 'ta: three\n\n']), e => events.push(e));
    expect(events).toEqual([
      { event: 'a', data: 'one\ntwo', id: undefined },
      { event: 'message', data: 'three', id: '7' },
    ]);
  });
});
