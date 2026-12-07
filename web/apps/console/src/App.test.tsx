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

import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { App } from './App';
import { signIn, storedToken } from './auth';
import { createHttpHost } from './host';

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

const review = (username: string) => json({ status: { userInfo: { username } } }, 201);

afterEach(() => vi.unstubAllGlobals());

describe('sign-in', () => {
  it('checks the token with the API server and keeps it only in sessionStorage', async () => {
    const user = userEvent.setup();
    const fetchMock = vi.fn(async (url: string, _init?: RequestInit) =>
      url.endsWith('/selfsubjectreviews')
        ? review('system:serviceaccount:headlamp:console-viewer')
        : url.startsWith('/k8s/')
        ? json({ items: [] })
        : json({ message: 'not found' }, 404)
    );
    vi.stubGlobal('fetch', fetchMock);
    render(<App />);

    await user.type(screen.getByLabelText('Kubernetes token'), 'tok-123');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));

    // The sidebar names a service account by its name and namespace; the whole user name is its title.
    expect(await screen.findByTitle('system:serviceaccount:headlamp:console-viewer')).toHaveTextContent('console-viewer');
    expect(within(screen.getByRole('navigation', { name: 'Views' })).getByRole('link', { name: 'Sessions' })).toBeInTheDocument();
    expect(storedToken()).toBe('tok-123');
    expect(window.localStorage.getItem('atalaya.token')).toBeNull();

    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe('/k8s/apis/authentication.k8s.io/v1/selfsubjectreviews');
    expect(new Headers(init?.headers).get('Authorization')).toBe('Bearer tok-123');

    await user.click(screen.getByRole('button', { name: 'Sign out' }));
    expect(storedToken()).toBeNull();
    expect(screen.getByLabelText('Kubernetes token')).toBeInTheDocument();
  });

  it('rejects a token the API server does not accept', async () => {
    const user = userEvent.setup();
    vi.stubGlobal('fetch', vi.fn(async () => json({ message: 'Unauthorized' }, 401)));
    render(<App />);
    await user.type(screen.getByLabelText('Kubernetes token'), 'bad');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('rejected the token');
    expect(storedToken()).toBeNull();
  });

  it('checks a stored token again after a reload and drops it if it expired', async () => {
    window.sessionStorage.setItem('atalaya.token', 'old');
    vi.stubGlobal('fetch', vi.fn(async () => json({}, 401)));
    render(<App />);
    expect(await screen.findByRole('alert')).toHaveTextContent('not valid or has expired');
    expect(storedToken()).toBeNull();
  });

  it('reports a backend that does not answer as the Kubernetes API', async () => {
    const html = new Response('<html></html>', { status: 200, headers: { 'Content-Type': 'text/html' } });
    await expect(signIn('t', vi.fn(async () => html) as unknown as typeof fetch)).rejects.toThrow(/did not answer as expected/);
  });

  it('joins a token pasted over several lines', async () => {
    const user = userEvent.setup();
    const fetchMock = vi.fn(async (url: string) =>
      url.endsWith('/selfsubjectreviews')
        ? new Response(JSON.stringify({ status: { userInfo: { username: 'system:serviceaccount:headlamp:console-viewer' } } }), { status: 201 })
        : new Response(JSON.stringify({ items: [] }), { status: 200 })
    );
    vi.stubGlobal('fetch', fetchMock);
    render(<App />);
    await user.click(screen.getByLabelText('Kubernetes token'));
    await user.paste('eyJhbGc.\n  eyJhdWQ\n.sig ');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));
    await screen.findByTitle('system:serviceaccount:headlamp:console-viewer');
    const [, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(new Headers(init.headers).get('Authorization')).toBe('Bearer eyJhbGc.eyJhdWQ.sig');
  });

  it('says a token with characters a header cannot carry is malformed, not that the API is unreachable', async () => {
    const fetchMock = vi.fn();
    await expect(signIn('abcédef', fetchMock as unknown as typeof fetch)).rejects.toThrow(/in one piece/);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('offers the views on simulated data without a cluster', async () => {
    const user = userEvent.setup();
    const fetchMock = vi.fn();
    vi.stubGlobal('fetch', fetchMock);
    render(<App />);
    await user.click(screen.getByRole('button', { name: 'Explore with simulated data' }));
    await user.click(within(screen.getByRole('navigation', { name: 'Views' })).getByRole('link', { name: 'Sessions' }));
    expect(await screen.findByRole('link', { name: 'sre-agent-x7k2p' })).toBeInTheDocument();
    expect(screen.getAllByText('Simulated data').length).toBeGreaterThan(0);
    await waitFor(() =>
      expect(within(screen.getByRole('navigation', { name: 'Views' })).getByRole('link', { name: 'Sessions' })).toHaveAttribute('aria-current', 'page')
    );
    expect(fetchMock).not.toHaveBeenCalled();
  });
});

describe('navigation on a narrow screen', () => {
  // The stylesheet shows the button and folds the navigation only on a narrow screen; what is checked
  // here is what the button says and does (web/e2e/responsive.mjs checks the layout in a browser).
  it('folds behind a button that says whether it is open, and folds again on a choice or Escape', async () => {
    const user = userEvent.setup();
    vi.stubGlobal('fetch', vi.fn());
    window.location.hash = '';
    render(<App />);
    await user.click(screen.getByRole('button', { name: 'Explore with simulated data' }));

    const menu = screen.getByRole('button', { name: /^Menu/ });
    expect(menu).toHaveAttribute('aria-expanded', 'false');
    const fold = document.getElementById(menu.getAttribute('aria-controls') ?? '');
    expect(fold).toContainElement(screen.getByRole('navigation', { name: 'Views' }));
    // The count of calls that wait for a person is on the button too: it is in sight while the menu is folded.
    await waitFor(() => expect(menu).toHaveAccessibleName('Menu 1 pending approvals'));

    await user.click(menu);
    expect(menu).toHaveAttribute('aria-expanded', 'true');
    expect(menu.closest('.shell-side')).toHaveAttribute('data-open');

    await user.click(within(screen.getByRole('navigation', { name: 'Views' })).getByRole('link', { name: 'Audit' }));
    await waitFor(() => expect(menu).toHaveAttribute('aria-expanded', 'false'));
    expect(menu.closest('.shell-side')).not.toHaveAttribute('data-open');

    await user.click(menu);
    await user.keyboard('{Escape}');
    expect(menu).toHaveAttribute('aria-expanded', 'false');
    expect(menu).toHaveFocus();
  });
});

describe('HTTP host', () => {
  it('sends the token to both APIs on the same origin, and no cookies', async () => {
    const calls: { url: string; init: RequestInit }[] = [];
    const fetcher = (async (url: string, init: RequestInit) => {
      calls.push({ url, init });
      return json({ items: [] });
    }) as unknown as typeof fetch;
    const host = createHttpHost({ token: 'tok', onUnauthorized: () => undefined, fetcher });
    await host.kube.list({ group: 'agents.tfg.dev', version: 'v1alpha1', plural: 'agents', kind: 'Agent', namespaced: true }, 'team-sre');
    await host.bff.decisions({ kind: 'egress' });

    expect(calls.map(c => c.url)).toEqual([
      '/k8s/apis/agents.tfg.dev/v1alpha1/namespaces/team-sre/agents',
      '/api/v1/decisions?kind=egress',
    ]);
    for (const call of calls) {
      expect(new Headers(call.init.headers).get('Authorization')).toBe('Bearer tok');
      expect(call.init.credentials).toBe('omit');
    }
  });

  it('signs the user out when the API server stops accepting the token', async () => {
    const onUnauthorized = vi.fn();
    const fetcher = (async () => json({ message: 'Unauthorized' }, 401)) as unknown as typeof fetch;
    const host = createHttpHost({ token: 'tok', onUnauthorized, fetcher });
    await expect(host.kube.list({ group: '', version: 'v1', plural: 'namespaces', kind: 'Namespace', namespaced: false })).rejects.toMatchObject({ status: 401 });
    expect(onUnauthorized).toHaveBeenCalled();
  });
});
