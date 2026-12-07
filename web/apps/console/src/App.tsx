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

// The standalone console: a thin shell around the shared views. It
// adds what Headlamp gives the plugin for free: sign-in, navigation and theme.

import {
  approvalPhase,
  AtalayaApp,
  Host,
  HostProvider,
  matchRoute,
  RESOURCES,
  RouteDefinition,
  ROUTES,
  ToolApproval,
  useKubeList,
} from '@atalaya/views';
import React from 'react';
import { Session, signIn, SignInError, storedToken, storeToken } from './auth';
import { Logo, MenuIcon, MoonIcon, NAV_ICONS, SignOutIcon, SunIcon } from './brand';
import { createHttpHost, createSimulatedHost } from './host';

type Theme = Host['theme'];

// The theme is the only thing kept in localStorage; the token never is (see auth.ts).
function savedTheme(): string | null {
  try {
    return window.localStorage.getItem('atalaya.theme');
  } catch {
    return null;
  }
}

/** The console is dark unless the user chose the light theme: the choice is remembered. */
function initialTheme(): Theme {
  return savedTheme() === 'light' ? 'light' : 'dark';
}

function useHashPath(): string {
  const read = () => window.location.hash.replace(/^#/, '') || '/';
  const [path, setPath] = React.useState(read);
  React.useEffect(() => {
    const onChange = () => setPath(read());
    window.addEventListener('hashchange', onChange);
    return () => window.removeEventListener('hashchange', onChange);
  }, []);
  return path;
}

const search = () => new URLSearchParams(window.location.search);

function ThemeButton(props: { theme: Theme; onToggle(): void }) {
  return (
    <button type="button" className="shell-button" onClick={props.onToggle}>
      {props.theme === 'dark' ? <SunIcon /> : <MoonIcon />}
      {props.theme === 'dark' ? 'Light theme' : 'Dark theme'}
    </button>
  );
}

const LAYERS = ['Isolated sandboxes', 'Controlled egress', 'Governed tools', 'Credentials out of reach'];

function SignIn(props: {
  message?: string;
  theme: Theme;
  onToggleTheme(): void;
  onSignedIn(session: Session): void;
  onSimulate(): void;
}) {
  const [token, setToken] = React.useState('');
  const [busy, setBusy] = React.useState(false);
  const [error, setError] = React.useState(props.message);

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    // A token copied from a terminal or a chat often comes broken over several
    // lines; a JWT has no whitespace, so all of it goes.
    const value = token.replace(/\s+/g, '');
    if (!value) return setError('Paste a token to sign in.');
    setBusy(true);
    setError(undefined);
    try {
      props.onSignedIn(await signIn(value));
    } catch (failure) {
      setError(failure instanceof SignInError ? failure.message : 'Sign-in failed.');
      setBusy(false);
    }
  };

  return (
    <main className="signin">
      <div className="signin-scene" aria-hidden="true" />
      <div className="signin-theme">
        <ThemeButton theme={props.theme} onToggle={props.onToggleTheme} />
      </div>
      <section className="signin-brand" aria-labelledby="signin-brand">
        <div className="signin-mark">
          <div className="signin-beam" aria-hidden="true" />
          <Logo size={92} beam={false} />
          <h1 id="signin-brand">Atalaya</h1>
        </div>
        <p className="signin-tagline">
          Every agent <em>in sight</em>.
        </p>
        <p className="signin-lead">
          Run AI agents on Kubernetes behind four layers of protection, and watch what each one does, asks for and
          is refused.
        </p>
        <ul className="signin-layers" aria-label="The four layers">
          {LAYERS.map((layer, index) => (
            <li key={layer}>
              <span aria-hidden="true">{index + 1}</span>
              {layer}
            </li>
          ))}
        </ul>
      </section>
      <form className="signin-card" onSubmit={submit} aria-labelledby="signin-title">
        <h2 id="signin-title">Sign in to the console</h2>
        <p>
          Use your Kubernetes token. The console acts with your own permissions: it shows and does what Kubernetes
          RBAC allows you.
        </p>
        <label htmlFor="token">Kubernetes token</label>
        <textarea
          id="token"
          rows={4}
          value={token}
          autoComplete="off"
          spellCheck={false}
          aria-describedby="token-help"
          aria-invalid={error ? true : undefined}
          onChange={event => setToken(event.target.value)}
        />
        <p id="token-help" className="signin-help">
          Get one with <code>kubectl create token &lt;service-account&gt;</code>. It stays in this browser tab and is
          forgotten when you close it.
        </p>
        {error && (
          <p className="signin-error" role="alert">
            {error}
          </p>
        )}
        <div className="signin-actions">
          <button type="submit" className="shell-button" data-variant="primary" disabled={busy}>
            {busy ? 'Checking…' : 'Sign in'}
          </button>
          <button type="button" className="shell-button" onClick={props.onSimulate}>
            Explore with simulated data
          </button>
        </div>
      </form>
    </main>
  );
}

// The navigation, in the order of the work: what happens now, what is allowed, what happened.
const NAV_GROUPS: { label: string; routes: string[] }[] = [
  { label: 'Operate', routes: ['overview', 'sessions', 'schedules', 'approvals'] },
  { label: 'Govern', routes: ['agents', 'models', 'connectors', 'policies', 'security'] },
  { label: 'Observe', routes: ['network', 'usage', 'audit'] },
];

/** The views of the navigation by group; one the groups do not name still shows, at the end. */
function navigation(): { label: string; routes: RouteDefinition[] }[] {
  const entries = ROUTES.filter(route => route.navigation);
  const grouped = NAV_GROUPS.map(group => ({
    label: group.label,
    routes: group.routes.flatMap(id => entries.filter(route => route.id === id)),
  }));
  const named = new Set(NAV_GROUPS.flatMap(group => group.routes));
  const rest = entries.filter(route => !named.has(route.id));
  return [...grouped, ...(rest.length > 0 ? [{ label: 'More', routes: rest }] : [])].filter(group => group.routes.length > 0);
}

/** Who is signed in, short enough for the sidebar: a service account by its name and namespace. */
function describeUser(username: string): { name: string; detail: string } {
  const account = username.match(/^system:serviceaccount:([^:]+):(.+)$/);
  if (account) return { name: account[2], detail: `${account[1]} service account` };
  return { name: username, detail: 'Signed in' };
}

function Sidebar(props: {
  host: Host;
  section: string | undefined;
  /** The path of the view on screen. */
  path: string;
  username: string | undefined;
  theme: Theme;
  onToggleTheme(): void;
  onSignOut(): void;
}) {
  const { host } = props;
  // The calls that wait for a person, wherever the user may see them; the same watch says whether the console is live.
  const approvals = useKubeList<ToolApproval>(RESOURCES.approvals);
  const [now, setNow] = React.useState(Date.now());
  React.useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 15000);
    return () => clearInterval(timer);
  }, []);
  const pending = approvals.items.filter(approval => approvalPhase(approval, now) === 'Pending').length;
  // This watch lasts as long as the console is open, and a watch can go quiet without ending (a proxy on
  // the way): the list is read again on every change of view, so the count is never older than that.
  const { reload } = approvals;
  const first = React.useRef(true);
  React.useEffect(() => {
    if (first.current) first.current = false;
    else reload();
  }, [props.path, reload]);
  // Reading it again is not news: once the watch has been live, a reload in progress still shows as live.
  const settled = React.useRef(approvals.state);
  if (approvals.state !== 'loading') settled.current = approvals.state;
  const user = props.username ? describeUser(props.username) : { name: 'Simulated data', detail: 'No cluster' };
  const live = host.simulated === 'all' ? 'simulated' : settled.current;

  // On a narrow screen the sidebar is a bar on top, and the navigation folds behind a button (shell.css).
  // The button exists at every width and is shown only there; on a wide screen nothing is ever folded.
  const [open, setOpen] = React.useState(false);
  const menu = React.useRef<HTMLButtonElement>(null);
  // Choosing a view folds the menu again.
  React.useEffect(() => setOpen(false), [props.path]);
  React.useEffect(() => {
    if (!open) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.defaultPrevented) return;
      setOpen(false);
      menu.current?.focus();
    };
    document.addEventListener('keydown', onKeyDown);
    return () => document.removeEventListener('keydown', onKeyDown);
  }, [open]);

  return (
    <aside className="shell-side" data-open={open || undefined}>
      <div className="shell-bar">
        <a className="shell-brand" href={host.href('/')}>
          <span className="shell-mark">
            <span className="shell-beam" aria-hidden="true" />
            <Logo size={34} beam={false} />
          </span>
          Atalaya
        </a>
        <button
          type="button"
          className="shell-button shell-menu"
          aria-expanded={open}
          aria-controls="shell-fold"
          ref={menu}
          onClick={() => setOpen(!open)}
        >
          <MenuIcon open={open} />
          Menu
          {pending > 0 && (
            <span className="shell-count" title="Calls waiting for a person">
              {pending}
              <span className="shell-sr-only"> pending approvals</span>
            </span>
          )}
        </button>
      </div>
      <div className="shell-fold" id="shell-fold">
        <nav className="shell-nav" aria-label="Views">
          {navigation().map(group => (
            <div className="shell-group" key={group.label}>
              <p className="shell-group-label" id={`nav-${group.label}`}>
                {group.label}
              </p>
              <ul aria-labelledby={`nav-${group.label}`}>
                {group.routes.map(route => (
                  <li key={route.id}>
                    <a href={host.href(route.path)} aria-current={route.section === props.section ? 'page' : undefined}>
                      {NAV_ICONS[route.id]}
                      <span className="shell-nav-label">{route.label}</span>
                      {route.id === 'approvals' && pending > 0 && (
                        <span className="shell-count" title="Calls waiting for a person">
                          {pending}
                          <span className="shell-sr-only"> pending</span>
                        </span>
                      )}
                    </a>
                  </li>
                ))}
              </ul>
            </div>
          ))}
        </nav>
        <div className="shell-foot">
          {/* Shown when it is known: an account that may not list approvals everywhere learns nothing from this watch. */}
          {live !== 'error' && (
            <div className="shell-live" data-state={live} role="status">
              <span className="shell-live-dot" aria-hidden="true" />
              {live === 'live' ? 'Live' : live === 'simulated' ? 'Simulated' : 'Connecting'}
              <span>{live === 'live' ? '· watching the cluster' : live === 'simulated' ? '· not a cluster' : ''}</span>
            </div>
          )}
          <div className="shell-user" title={props.username ?? 'The console is running on simulated data'}>
            <span className="shell-avatar" aria-hidden="true">
              {user.name.slice(0, 1)}
            </span>
            <span className="shell-user-name">{user.name}</span>
            <span className="shell-user-sub">{user.detail}</span>
          </div>
          <div className="shell-actions">
            <ThemeButton theme={props.theme} onToggle={props.onToggleTheme} />
            <button type="button" className="shell-button" onClick={props.onSignOut}>
              <SignOutIcon />
              {props.username ? 'Sign out' : 'Leave'}
            </button>
          </div>
        </div>
      </div>
    </aside>
  );
}

type Mode = { kind: 'checking' } | { kind: 'signed-out'; message?: string } | { kind: 'cluster'; session: Session } | { kind: 'simulated' };

export function App() {
  const [theme, setTheme] = React.useState<Theme>(initialTheme);
  const [mode, setMode] = React.useState<Mode>(() => {
    if (search().has('simulated') || import.meta.env.VITE_ATALAYA_SIMULATED === '1') return { kind: 'simulated' };
    return storedToken() ? { kind: 'checking' } : { kind: 'signed-out' };
  });
  const path = useHashPath();
  const main = React.useRef<HTMLElement>(null);

  // Before anything is painted or measured: the charts read their colors from the page once it has the theme.
  React.useLayoutEffect(() => {
    document.documentElement.dataset.theme = theme;
    try {
      window.localStorage.setItem('atalaya.theme', theme);
    } catch {
      // Storage disabled: the theme lasts until the page is reloaded.
    }
  }, [theme]);

  // A token kept from before a reload is checked again before it is trusted.
  React.useEffect(() => {
    if (mode.kind !== 'checking') return;
    let stopped = false;
    signIn(storedToken() ?? '').then(
      session => !stopped && setMode({ kind: 'cluster', session }),
      (error: Error) => {
        if (stopped) return;
        storeToken(null);
        setMode({ kind: 'signed-out', message: error.message });
      }
    );
    return () => {
      stopped = true;
    };
  }, [mode.kind]);

  const signOut = React.useCallback((message?: string) => {
    storeToken(null);
    setMode({ kind: 'signed-out', message });
  }, []);

  const token = mode.kind === 'cluster' ? mode.session.token : undefined;
  const clients = React.useMemo(() => {
    if (mode.kind === 'simulated') return createSimulatedHost();
    if (!token) return undefined;
    return createHttpHost({
      token,
      simulateBff: search().get('bff') === 'simulated',
      onUnauthorized: () => signOut('Your session has expired. Sign in again.'),
    });
  }, [mode.kind, token, signOut]);
  const host = React.useMemo<Host | undefined>(() => (clients ? { ...clients, theme } : undefined), [clients, theme]);

  const toggleTheme = () => setTheme(theme === 'dark' ? 'light' : 'dark');

  if (mode.kind === 'checking') {
    return (
      <main className="signin" data-plain="" role="status">
        <div className="signin-scene" aria-hidden="true" />
        <Logo size={48} />
        Checking your session…
      </main>
    );
  }
  if (!host) {
    return (
      <SignIn
        message={mode.kind === 'signed-out' ? mode.message : undefined}
        theme={theme}
        onToggleTheme={toggleTheme}
        onSimulate={() => setMode({ kind: 'simulated' })}
        onSignedIn={session => {
          storeToken(session.token);
          setMode({ kind: 'cluster', session });
        }}
      />
    );
  }

  const section = matchRoute(path)?.route.section;
  return (
    <div className="shell">
      {/* Not a link to "#main": the fragment is the console's routing. */}
      <button type="button" className="shell-skip" onClick={() => main.current?.focus()}>
        Skip to content
      </button>
      <HostProvider host={host}>
        <Sidebar
          host={host}
          section={section}
          path={path}
          username={mode.kind === 'cluster' ? mode.session.username : undefined}
          theme={theme}
          onToggleTheme={toggleTheme}
          onSignOut={() => signOut()}
        />
      </HostProvider>
      <main id="main" className="shell-main" tabIndex={-1} ref={main}>
        <AtalayaApp host={host} path={path} />
      </main>
    </div>
  );
}
