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

import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Agent, RESOURCES } from '../kube/types';
import { createHarness, renderView } from '../test/harness';

describe('Agents', () => {
  it('lists the agents with isolation and readiness', async () => {
    renderView('/agents');
    const row = (await screen.findByRole('link', { name: 'docs-agent' })).closest('tr')!;
    expect(within(row).getByText('Container')).toBeInTheDocument();
    expect(within(row).getByText('No')).toBeInTheDocument();
    const ready = screen.getByRole('link', { name: 'incident-responder' }).closest('tr')!;
    expect(within(ready).getByText('MicroVM')).toBeInTheDocument();
    expect(within(ready).getByText('2 / 2')).toBeInTheDocument();
  });

  it('shows effective permissions, conditions and sessions of an agent', async () => {
    renderView('/agents/team-sre/sre-agent');
    const permissions = await screen.findByRole('region', { name: 'Effective permissions' });
    const row = within(permissions).getByText('dynatrace-prod').closest('tr')!;
    expect(within(row).getByText('query_metrics')).toBeInTheDocument();
    // The tool that needs a person and the one a policy denies are marked as such, and the grant is named.
    const cells = within(row).getAllByRole('cell');
    expect(within(cells[2]).getByText('create_maintenance_window')).toBeInTheDocument();
    expect(within(cells[3]).getByText('close_problem')).toBeInTheDocument();
    expect(within(cells[4]).getByText('sre-dynatrace')).toBeInTheDocument();
    expect(within(permissions).getByText(/Agent policies bound to it: docs, guardrails/)).toBeInTheDocument();

    const conditions = screen.getByRole('region', { name: 'Conditions' });
    expect(within(conditions).getByText('EgressEnforced')).toBeInTheDocument();

    const sessions = screen.getByRole('region', { name: 'Sessions (3)' });
    expect(within(sessions).getByRole('link', { name: 'sre-agent-x7k2p' })).toBeInTheDocument();
    expect(within(sessions).queryByRole('link', { name: 'incident-responder-q2m4z' })).not.toBeInTheDocument();
  });

  it('says what it means when an agent has no permissions', async () => {
    renderView('/agents/team-sre/docs-agent');
    expect(await screen.findByText('No connector reachable')).toBeInTheDocument();
    expect(screen.getByText(/every tool call is denied/)).toBeInTheDocument();
  });

  it('creates an agent from a form generated from the CRD schema', async () => {
    const user = userEvent.setup();
    const { kube, visited } = renderView('/agents');
    await user.click(await screen.findByRole('button', { name: 'New agent' }));
    const dialog = await screen.findByRole('dialog', { name: 'New agent' });
    await user.type(await within(dialog).findByRole('combobox', { name: /Namespace/ }), 'team-sre');
    await user.type(within(dialog).getAllByRole('textbox', { name: 'Name' })[0], 'Bad Name');
    await user.type(within(dialog).getByRole('textbox', { name: /Image/ }), 'ghcr.io/example/new:1');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText(/Lower case letters/)).toBeInTheDocument();

    const name = within(dialog).getAllByRole('textbox', { name: 'Name' })[0];
    await user.clear(name);
    await user.type(name, 'new-agent');
    // Enumerations of the schema become selects; nested optional objects are collapsed groups.
    await user.click(within(dialog).getByText('Requirements (optional)'));
    await user.selectOptions(within(dialog).getByRole('combobox', { name: /Isolation/ }), 'microvm');
    await user.click(within(dialog).getByText('Warm pool (optional)'));
    await user.type(within(dialog).getByRole('spinbutton', { name: /Replicas/ }), '3');
    await user.type(within(dialog).getByRole('textbox', { name: 'Labels' }), 'role=responder');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText(/kind: Agent/)).toHaveTextContent('role: responder');
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(visited).toEqual(['/agents/team-sre/new-agent']));
    const created = await kube.get<Agent>(RESOURCES.agents, 'team-sre', 'new-agent');
    expect(created.spec).toEqual({
      image: 'ghcr.io/example/new:1',
      requirements: { isolation: 'microvm' },
      warmPool: { replicas: 3 },
    });
    expect(created.metadata.labels).toEqual({ role: 'responder' });
  });

  it('explains an RBAC denial on the list', async () => {
    const harness = createHarness();
    harness.kube.forbid('list', RESOURCES.agents);
    renderView('/agents', harness);
    expect(await screen.findByRole('alert')).toHaveTextContent('Your account is not allowed to list agents');
  });
});
