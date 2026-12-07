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
import { mergePatchFor } from '../forms/SchemaForm';
import { HostProvider } from '../host';
import { AgentPolicy, Budget, Connector, ConnectorGrant, PolicyBinding, RESOURCES } from '../kube/types';
import { createHarness, renderView } from '../test/harness';
import { DestinationsMap } from './NetworkMap';

// Creating, changing and deleting the objects of the platform from the views: the form
// comes from the kind's schema, the object is shown as YAML before anything is sent, and
// deleting always asks first.

describe('mergePatchFor', () => {
  it('sends what changed, null for what is gone, and lists whole', () => {
    expect(
      mergePatchFor(
        { a: 1, b: { c: 2, d: 3 }, list: [1, 2], gone: 'x', same: { k: 'v' } },
        { a: 1, b: { c: 5 }, list: [1], same: { k: 'v' }, added: true }
      )
    ).toEqual({ b: { c: 5, d: null }, list: [1], gone: null, added: true });
  });
});

describe('Network: from a denial to a rule', () => {
  it('prepares an agent policy for a blocked host, then its binding, and applies nothing by itself', async () => {
    const user = userEvent.setup();
    const { kube } = renderView('/network');
    await user.click(await screen.findByRole('button', { name: 'Allow pastebin.com:443 with an agent policy' }));
    let dialog = await screen.findByRole('dialog', { name: 'Allow pastebin.com:443' });
    expect(await within(dialog).findByText('Prepared from a blocked destination')).toBeInTheDocument();
    expect(within(dialog).getByRole('textbox', { name: /^Name/ })).toHaveValue('allow-pastebin-com');
    expect(within(dialog).getByRole('textbox', { name: /^Host/ })).toHaveValue('pastebin.com');
    const before = (await kube.list<AgentPolicy>(RESOURCES.agentPolicies)).items.length;

    await user.clear(within(dialog).getByRole('combobox', { name: /Namespace/ }));
    await user.type(within(dialog).getByRole('combobox', { name: /Namespace/ }), 'team-sre');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    const yaml = within(dialog).getByText(/kind: AgentPolicy/);
    expect(yaml).toHaveTextContent('- pastebin.com');
    expect(yaml).toHaveTextContent('namespace: team-sre');
    // Reviewing is not applying.
    expect((await kube.list<AgentPolicy>(RESOURCES.agentPolicies)).items).toHaveLength(before);

    await user.click(within(dialog).getByRole('button', { name: 'Create' }));
    const created = await kube.get<AgentPolicy>(RESOURCES.agentPolicies, 'team-sre', 'allow-pastebin-com');
    expect(created.spec).toEqual({ egress: { allow: [{ hosts: ['pastebin.com'], ports: [443] }] } });
    // Then the binding, to the agents that were blocked; nothing is bound until it is confirmed.
    dialog = await screen.findByRole('dialog', { name: 'Bind allow-pastebin-com' });
    expect(await within(dialog).findByRole('checkbox', { name: 'docs-agent' })).toBeChecked();
    expect(within(dialog).getByRole('checkbox', { name: 'sre-agent' })).not.toBeChecked();
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect((await kube.get<PolicyBinding>(RESOURCES.policyBindings, 'team-sre', 'allow-pastebin-com')).spec).toEqual({
      policies: [{ name: 'allow-pastebin-com' }],
      agents: ['docs-agent'],
    });
    // The Network view sums the policies up; they are managed in Policies.
    expect(await screen.findByText(/4 agent policies allow 5 sites and deny 1 site/)).toBeInTheDocument();
  });

  it('plots the destinations by location only when the backend sends locations', async () => {
    // Without locations there is the graph, and no frame waiting for a map (NetworkGraph.test.tsx).
    renderView('/network');
    expect(await screen.findByRole('img', { name: /^Graph of 3 agents/ })).toBeInTheDocument();
    expect(screen.queryByText('Destinations by location')).not.toBeInTheDocument();

    const destination = { host: 'example.com', port: 443, allowed: 3, denied: 1, agents: ['a'], lastSeen: new Date().toISOString() };
    render(
      <HostProvider host={createHarness().host}>
        <DestinationsMap
          data={{
            origin: { latitude: 40.4, longitude: -3.7, label: 'Cluster' },
            items: [{ ...destination, geo: { latitude: 37.4, longitude: -122.1, country: 'US' } }, { ...destination, host: 'nowhere.test' }],
          }}
        />
      </HostProvider>
    );
    expect(screen.getByRole('img', { name: /^1 of the 2 destinations by longitude and latitude/ })).toBeInTheDocument();
  });
});

/** The grants are in the Tools tab of Policies. */
async function openTools(user: ReturnType<typeof userEvent.setup>, harness = createHarness()) {
  const rendered = renderView('/policies', harness);
  await user.click(await screen.findByRole('button', { name: 'Tools' }));
  return rendered;
}

describe('Connectors and grants', () => {
  it('changes a grant: the patch drops what was removed, after showing the YAML', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    const patch = vi.spyOn(harness.kube, 'patch');
    await openTools(user, harness);
    await user.click(await screen.findByRole('button', { name: 'Edit sre-dynatrace' }));
    const dialog = await screen.findByRole('dialog', { name: 'Edit ConnectorGrant sre-dynatrace' });
    // The name of an existing object cannot change.
    expect((await within(dialog).findAllByRole('textbox', { name: /^Name/ }))[0]).toHaveAttribute('readonly');
    // The second rule goes away; the first one loses a tool.
    await user.click(within(dialog).getByRole('button', { name: 'Remove Tools 2' }));
    const tools = within(within(dialog).getByRole('group', { name: 'Tools 1' })).getByRole('textbox', { name: /Tools/ });
    await user.clear(tools);
    await user.type(tools, 'query_metrics');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText(/kind: ConnectorGrant/)).not.toHaveTextContent('create_maintenance_window');
    expect(patch).not.toHaveBeenCalled();
    await user.click(within(dialog).getByRole('button', { name: 'Apply changes' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(patch).toHaveBeenCalledWith(RESOURCES.grants, undefined, 'sre-dynatrace', {
      spec: { tools: [{ name: 'read', tools: ['query_metrics'] }] },
    });
    const grant = await harness.kube.get<ConnectorGrant>(RESOURCES.grants, undefined, 'sre-dynatrace');
    expect(grant.spec.tools).toEqual([{ name: 'read', tools: ['query_metrics'] }]);
    expect(grant.spec.connector).toBe('dynatrace-prod');
  });

  it('deletes only after a confirmation that says what is lost', async () => {
    const user = userEvent.setup();
    const { kube } = await openTools(user);
    await user.click(await screen.findByRole('button', { name: 'Delete sre-github' }));
    const dialog = await screen.findByRole('dialog', { name: 'Delete ConnectorGrant sre-github?' });
    expect(dialog).toHaveTextContent('lose what only this grant allows them');
    // Opening the dialog deletes nothing, and the focus is not on the button that does.
    await kube.get(RESOURCES.grants, undefined, 'sre-github');
    expect(within(dialog).getByRole('button', { name: 'Delete sre-github' })).not.toHaveFocus();
    await user.click(within(dialog).getByRole('button', { name: 'Keep it' }));
    await kube.get(RESOURCES.grants, undefined, 'sre-github');

    await user.click(screen.getByRole('button', { name: 'Delete sre-github' }));
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete sre-github' }));
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Edit sre-github' })).not.toBeInTheDocument());
    await expect(kube.get(RESOURCES.grants, undefined, 'sre-github')).rejects.toMatchObject({ status: 404 });
  });

  it('creates a connector with a reference to its secret, and only the block of its type', async () => {
    const user = userEvent.setup();
    const { kube } = renderView('/connectors');
    await user.click(await screen.findByRole('button', { name: 'New connector' }));
    const dialog = await screen.findByRole('dialog', { name: 'New connector' });
    await user.type(await within(dialog).findByRole('textbox', { name: /^Name/ }), 'status-page');
    await user.selectOptions(within(dialog).getByRole('combobox', { name: /^Type/ }), 'mcp');
    // Only the block of the chosen type is offered.
    expect(within(dialog).queryByText('SSH (optional)')).not.toBeInTheDocument();
    await user.type(within(dialog).getByRole('textbox', { name: /^URL/ }), 'https://status.example/mcp');
    await user.click(within(dialog).getByText('Auth (optional)'));
    await user.type(within(dialog).getByRole('textbox', { name: /Path/ }), 'platform/connectors/status');
    // A secret is named, never typed: there is no field for a value.
    expect(within(dialog).getByText(/never its value/)).toBeInTheDocument();
    expect(within(dialog).queryByRole('textbox', { name: /value|password|token/i })).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    const created = await kube.get<Connector>(RESOURCES.connectors, undefined, 'status-page');
    expect(created.spec).toEqual({
      type: 'mcp',
      mcp: { url: 'https://status.example/mcp', auth: { secretRef: { path: 'platform/connectors/status' } } },
    });
  });

  it('says which agents each grant reaches', async () => {
    await openTools(userEvent.setup());
    const row = (await screen.findByRole('button', { name: 'Edit sre-dynatrace' })).closest('tr')!;
    // status.matchedAgents is the count; the names come from the agents' effective permissions.
    expect(within(row).getByRole('link', { name: 'team-sre/sre-agent' })).toBeInTheDocument();
  });

  it('disables the actions RBAC does not allow, with the reason', async () => {
    const harness = createHarness();
    harness.kube.forbid('patch', RESOURCES.connectors);
    harness.kube.forbid('delete', RESOURCES.connectors);
    renderView('/connectors', harness);
    const edit = await screen.findByRole('button', { name: 'Edit github-api' });
    await waitFor(() => expect(edit).toBeDisabled());
    expect(edit).toHaveAttribute('title', 'Your account is not allowed to patch connectors');
    expect(screen.getByRole('button', { name: 'Delete github-api' })).toBeDisabled();
  });
});

describe('Budgets', () => {
  it('creates a budget and changes its limits', async () => {
    const user = userEvent.setup();
    const { kube } = renderView('/usage');
    await user.click(await screen.findByRole('button', { name: 'New budget' }));
    let dialog = await screen.findByRole('dialog', { name: 'New budget' });
    await user.type(await within(dialog).findByRole('combobox', { name: /Namespace/ }), 'team-docs');
    await user.type(within(dialog).getByRole('textbox', { name: /^Name/ }), 'docs-daily');
    await user.type(within(dialog).getByRole('textbox', { name: /Cost \(EUR\)/ }), '2.50');
    await user.selectOptions(within(dialog).getByRole('combobox', { name: /Period/ }), 'Daily');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    // The amount stays a string, as the API expects money.
    expect(within(dialog).getByText(/kind: Budget/)).toHaveTextContent('costEUR: "2.50"');
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect((await kube.get<Budget>(RESOURCES.budgets, 'team-docs', 'docs-daily')).spec).toEqual({
      limits: { costEUR: '2.50' },
      period: 'Daily',
    });

    await user.click((await screen.findAllByRole('button', { name: 'Edit docs-daily' }))[0]);
    dialog = await screen.findByRole('dialog', { name: 'Edit Budget docs-daily' });
    await user.type(await within(dialog).findByRole('spinbutton', { name: /Tokens/ }), '1000');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    await user.click(within(dialog).getByRole('button', { name: 'Apply changes' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect((await kube.get<Budget>(RESOURCES.budgets, 'team-docs', 'docs-daily')).spec.limits).toEqual({ costEUR: '2.50', tokens: 1000 });
  });
});

describe('Agents', () => {
  it('creates an agent with a model chosen among the configured ones and the reference image by default', async () => {
    const user = userEvent.setup();
    const { kube, visited } = renderView('/agents');
    await user.click(await screen.findByRole('button', { name: 'New agent' }));
    const dialog = await screen.findByRole('dialog', { name: 'New agent' });
    await user.type(await within(dialog).findByRole('textbox', { name: /^Name/ }), 'writer');
    await user.clear(within(dialog).getByRole('combobox', { name: /Namespace/ }));
    await user.type(within(dialog).getByRole('combobox', { name: /Namespace/ }), 'team-sre');

    // The image is optional: its field says what runs when it is left empty.
    const image = within(dialog).getByRole('textbox', { name: /^Image/ });
    expect(image).not.toHaveAttribute('aria-required');
    expect(image).toHaveAttribute('placeholder', 'atalaya.local/reference-agent:dev');

    // The models are those of the provider chosen, among the providers configured.
    const provider = within(dialog).getByRole('combobox', { name: /^Provider/ });
    const options = (select: HTMLElement) => within(select).getAllByRole('option').map(option => option.textContent);
    expect(options(provider)).toEqual(['Select…', 'anthropic', 'local-ollama']);
    await user.selectOptions(provider, 'local-ollama');
    const model = within(dialog).getByRole('combobox', { name: /^Model/ });
    expect(options(model)).toEqual(['Select…', 'llama3.2', 'qwen2.5-coder:7b']);
    await user.selectOptions(model, 'qwen2.5-coder:7b');

    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText(/kind: Agent/)).toHaveTextContent('spec: image: "atalaya.local/reference-agent:dev"');
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));
    // Created, the console goes to the agent's page.
    await waitFor(() => expect(visited).toEqual(['/agents/team-sre/writer']));
    const created = await kube.get<{ spec: object }>(RESOURCES.agents, 'team-sre', 'writer');
    expect(created.spec).toMatchObject({
      image: 'atalaya.local/reference-agent:dev',
      model: { provider: 'local-ollama', name: 'qwen2.5-coder:7b' },
    });
  });

  it('changes and deletes an agent from its page', async () => {
    const user = userEvent.setup();
    const { kube, visited } = renderView('/agents/team-sre/docs-agent');
    await user.click(await screen.findByRole('button', { name: 'Edit agent' }));
    const dialog = await screen.findByRole('dialog', { name: 'Edit agent docs-agent' });
    const labels = await within(dialog).findByRole('textbox', { name: 'Labels' });
    expect(labels).toHaveValue('role=responder');
    await user.clear(labels);
    await user.type(labels, 'role=writer');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    await user.click(within(dialog).getByRole('button', { name: 'Apply changes' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect((await kube.get<{ metadata: { labels: object } }>(RESOURCES.agents, 'team-sre', 'docs-agent')).metadata.labels).toEqual({ role: 'writer' });

    await user.click(screen.getByRole('button', { name: 'Delete agent' }));
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete docs-agent' }));
    await waitFor(() => expect(visited).toEqual(['/agents']));
  });
});
