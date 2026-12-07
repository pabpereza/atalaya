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

// The Should views have a minimal finish: these tests check that each one
// renders its data and degrades to an empty state without the BFF.

import { screen, waitFor, within } from '@testing-library/react';
import { createUnavailableBffClient } from '../bff/mock';
import { matchRoute, ROUTES } from '../routes';
import { createHarness, renderView } from '../test/harness';

const withoutBff = () => createHarness({ bff: createUnavailableBffClient() });

describe('routes', () => {
  it('matches paths and extracts parameters', () => {
    expect(matchRoute('/')?.route.id).toBe('overview');
    expect(matchRoute('/sessions/')?.route.id).toBe('sessions');
    expect(matchRoute('/sessions/team-sre/s%201')).toMatchObject({ route: { id: 'session' }, params: { namespace: 'team-sre', name: 's 1' } });
    expect(matchRoute('/nope')).toBeUndefined();
    expect(ROUTES.filter(r => r.navigation).map(r => r.label)).toEqual([
      'Overview', 'Sessions', 'Schedules', 'Approvals', 'Agents', 'Models', 'Connectors', 'Policies', 'Security', 'Network', 'Usage', 'Audit',
    ]);
  });

  it('shows a not-found page for an unknown path', () => {
    renderView('/nope');
    expect(screen.getByText('Page not found')).toBeInTheDocument();
  });
});

describe('Overview', () => {
  it('summarizes the Kubernetes state and keeps working without the BFF', async () => {
    renderView('/', withoutBff());
    const stat = (label: string) => screen.getByText(label).closest('.at-stat') as HTMLElement;
    await waitFor(() => expect(within(stat('Agents ready')).getByText('2 / 3')).toBeInTheDocument());
    expect(within(stat('Active sessions')).getByText('3')).toBeInTheDocument();
    expect(within(stat('Pending approvals')).getByText('1')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'incident-responder-q2m4z' })).toBeInTheDocument();
    expect(await screen.findByText('No policy decisions yet')).toBeInTheDocument();
  });
});

describe('Network', () => {
  it('shows the map, the Sankey, the time series and the destinations', async () => {
    renderView('/network');
    expect(await screen.findByRole('img', { name: /^Graph of 3 agents and the 6 destinations/ })).toBeInTheDocument();
    expect(await screen.findByRole('img', { name: /from each agent to each destination/ })).toBeInTheDocument();
    expect(await screen.findByRole('img', { name: 'Allowed and blocked connections over time' })).toBeInTheDocument();
    const row = (await screen.findByText('pastebin.com:443')).closest('tr')!;
    expect(within(row).getByText('Blocked')).toBeInTheDocument();
  });

  it('degrades without the BFF', async () => {
    renderView('/network', withoutBff());
    // The flows feed the map and the Sankey, and the time series is a third query.
    await waitFor(() => expect(screen.getAllByText('No network activity yet')).toHaveLength(3));
    // The agent policies come from Kubernetes and stay, summed up with a link to where they are managed.
    expect(screen.getAllByText('No destinations yet')).toHaveLength(1);
    expect(await screen.findByText(/3 agent policies allow 4 sites and deny 1 site/)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Manage the agent policies in Policies' })).toBeInTheDocument();
  });
});

describe('Usage', () => {
  it('shows the budgets from Kubernetes even without the BFF', async () => {
    renderView('/usage', withoutBff());
    const row = (await screen.findByText('docs-agent')).closest('tr')!;
    expect(within(row).getByText(/Exceeded: calls denied/)).toBeInTheDocument();
    expect(within(row).getByRole('meter', { name: 'Tokens used of the budget' })).toHaveAttribute('aria-valuetext', '107%');
    await waitFor(() => expect(screen.getAllByText('No usage data yet')).toHaveLength(2));
  });

  it('shows usage by agent and model from the BFF', async () => {
    renderView('/usage');
    const table = await screen.findByRole('table', { name: 'Usage by agent and model' });
    expect(within(table).getByText('qwen2.5-3b')).toBeInTheDocument();
    expect(within(table).getByText('0.70 €')).toBeInTheDocument();
  });
});

describe('Connectors', () => {
  it('lists connectors and the agents that reach each connector, never a secret value', async () => {
    renderView('/connectors');
    const connectors = await screen.findByRole('table', { name: 'Connectors' });
    const row = within(connectors).getByText('dynatrace-prod').closest('tr')!;
    expect(within(row).getByText('MCP')).toBeInTheDocument();
    // Only the reference to the secret is shown.
    expect(within(row).getByText('openbao:platform/connectors/dynatrace#token')).toBeInTheDocument();
    expect(within(row).getByRole('link', { name: 'team-sre/sre-agent' })).toBeInTheDocument();

    // The grants are edited in Policies; the connectors view points there.
    expect(screen.queryByRole('table', { name: 'Connector grants' })).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Policies' })).toBeInTheDocument();
  });
});
