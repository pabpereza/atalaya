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

// The views and the paths they live on. Both shells mount <AtalayaApp> and map
// these paths onto their own routing; the list also drives their navigation.

import React from 'react';
import { Host, HostProvider } from './host';
import { NamespaceProvider } from './namespace';
import { PaletteProvider } from './ui/Chart';
import { EmptyState, Link, Notice } from './ui/components';
import './ui/styles.css';
import { AgentDetailView, AgentsView } from './views/Agents';
import { ApprovalsView } from './views/Approvals';
import { AuditView } from './views/Audit';
import { ConnectorsView } from './views/Connectors';
import { HomeView } from './views/Home';
import { ModelDetailView, ModelsView } from './views/Models';
import { NetworkView } from './views/Network';
import { PoliciesView } from './views/Policies';
import { ScheduleDetailView, SchedulesView } from './views/Schedules';
import { SecurityView } from './views/Security';
import { SessionDetailView } from './views/SessionDetail';
import { SessionsView } from './views/Sessions';
import { UsageView } from './views/Usage';

export interface RouteDefinition {
  id: string;
  /** Path pattern; `:name` segments are parameters. */
  path: string;
  label: string;
  /** Entry of the navigation this route belongs to (its own id for top-level views). */
  section: string;
  /** Whether it appears in the navigation. Detail views do not. */
  navigation: boolean;
  render(params: Record<string, string>): React.ReactNode;
}

export const ROUTES: RouteDefinition[] = [
  { id: 'overview', path: '/', label: 'Overview', section: 'overview', navigation: true, render: () => <HomeView /> },
  { id: 'sessions', path: '/sessions', label: 'Sessions', section: 'sessions', navigation: true, render: () => <SessionsView /> },
  {
    id: 'session',
    path: '/sessions/:namespace/:name',
    label: 'Session',
    section: 'sessions',
    navigation: false,
    render: p => <SessionDetailView namespace={p.namespace} name={p.name} />,
  },
  { id: 'schedules', path: '/schedules', label: 'Schedules', section: 'schedules', navigation: true, render: () => <SchedulesView /> },
  {
    id: 'schedule',
    path: '/schedules/:namespace/:name',
    label: 'Schedule',
    section: 'schedules',
    navigation: false,
    render: p => <ScheduleDetailView namespace={p.namespace} name={p.name} />,
  },
  { id: 'approvals', path: '/approvals', label: 'Approvals', section: 'approvals', navigation: true, render: () => <ApprovalsView /> },
  { id: 'agents', path: '/agents', label: 'Agents', section: 'agents', navigation: true, render: () => <AgentsView /> },
  {
    id: 'agent',
    path: '/agents/:namespace/:name',
    label: 'Agent',
    section: 'agents',
    navigation: false,
    render: p => <AgentDetailView namespace={p.namespace} name={p.name} />,
  },
  { id: 'models', path: '/models', label: 'Models', section: 'models', navigation: true, render: () => <ModelsView /> },
  { id: 'model', path: '/models/:name', label: 'Model provider', section: 'models', navigation: false, render: p => <ModelDetailView name={p.name} /> },
  { id: 'connectors', path: '/connectors', label: 'Connectors', section: 'connectors', navigation: true, render: () => <ConnectorsView /> },
  { id: 'policies', path: '/policies', label: 'Policies', section: 'policies', navigation: true, render: () => <PoliciesView /> },
  {
    id: 'agent-policies',
    path: '/policies/:namespace/:name',
    label: 'Policies of an agent',
    section: 'policies',
    navigation: false,
    // Keyed by the agent: another agent's policies start from a clean view.
    render: p => <PoliciesView key={`${p.namespace}/${p.name}`} agent={`${p.namespace}/${p.name}`} />,
  },
  { id: 'security', path: '/security', label: 'Security', section: 'security', navigation: true, render: () => <SecurityView /> },
  { id: 'network', path: '/network', label: 'Network', section: 'network', navigation: true, render: () => <NetworkView /> },
  { id: 'usage', path: '/usage', label: 'Usage', section: 'usage', navigation: true, render: () => <UsageView /> },
  { id: 'audit', path: '/audit', label: 'Audit', section: 'audit', navigation: true, render: () => <AuditView /> },
];

export function matchRoute(path: string): { route: RouteDefinition; params: Record<string, string> } | undefined {
  const clean = path.split(/[?#]/)[0].replace(/\/+$/, '') || '/';
  const segments = clean.split('/');
  for (const route of ROUTES) {
    const pattern = route.path.split('/');
    if (pattern.length !== segments.length) continue;
    const params: Record<string, string> = {};
    const matches = pattern.every((part, index) => {
      if (part.startsWith(':')) {
        params[part.slice(1)] = decodeURIComponent(segments[index]);
        return segments[index] !== '';
      }
      return part === segments[index];
    });
    if (matches) return { route, params };
  }
  return undefined;
}

class ErrorBoundary extends React.Component<{ children: React.ReactNode }, { error?: Error }> {
  override state: { error?: Error } = {};

  static getDerivedStateFromError(error: Error) {
    return { error };
  }

  override render() {
    if (this.state.error) {
      // A bug in a view must not take the shell (Headlamp, or the console's navigation) down with it.
      return (
        <Notice tone="danger" title="This view failed to render">
          {this.state.error.message}
        </Notice>
      );
    }
    return this.props.children;
  }
}

/** Renders the view that lives on `path`, wired to the shell through `host`. */
export function AtalayaApp(props: { host: Host; path: string }) {
  const match = matchRoute(props.path);
  // The element the tokens are set on: the charts read their colors from it.
  const [root, setRoot] = React.useState<HTMLDivElement | null>(null);
  return (
    <HostProvider host={props.host}>
      <NamespaceProvider>
        <div className="atalaya" data-theme={props.host.theme} style={props.host.themeTokens as React.CSSProperties} ref={setRoot}>
          <PaletteProvider root={root}>
            <ErrorBoundary key={props.path}>
              {match ? (
                match.route.render(match.params)
              ) : (
                <EmptyState title="Page not found">
                  There is no view at this address. <Link to="/">Go to the overview</Link>
                </EmptyState>
              )}
            </ErrorBoundary>
          </PaletteProvider>
        </div>
      </NamespaceProvider>
    </HostProvider>
  );
}
