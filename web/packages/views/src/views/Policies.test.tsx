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
import { AgentPolicy, Budget, ConnectorGrant, PolicyBinding, RESOURCES } from '../kube/types';
import { createHarness, renderView } from '../test/harness';

// Policies: reusable agent policies applied by bindings, grants for the tools of a connector,
// budgets; what applies to one agent, combined, and shortcuts for that agent alone.

describe('Policies, by agent', () => {
  it('shows what applies to an agent, and where each permission comes from', async () => {
    renderView('/policies/team-sre/sre-agent');
    const bound = await screen.findByRole('table', { name: 'Policies bound to team-sre/sre-agent' });
    expect(within(within(bound).getByText('docs').closest('tr')!).getByText('responders')).toBeInTheDocument();
    expect(within(within(bound).getByText('guardrails').closest('tr')!).getByText('team-guardrails')).toBeInTheDocument();
    expect(within(bound).queryByText('incident-sites')).not.toBeInTheDocument();

    const sites = await screen.findByRole('table', { name: 'Sites team-sre/sre-agent may reach' });
    const docs = within(sites).getByText('docs.nginx.com').closest('tr')!;
    expect(within(docs).getByText('docs')).toBeInTheDocument();
    expect(within(docs).getByText('Allowed')).toBeInTheDocument();

    // Tools, combined: a grant allows, a policy denies or holds for approval.
    const tools = await screen.findByRole('table', { name: 'Tools of team-sre/sre-agent' });
    const close = within(tools).getByText('close_problem').closest('tr')!;
    expect(within(close).getByText('Denied')).toBeInTheDocument();
    expect(close).toHaveTextContent('denied by AgentPolicy/team-sre/guardrails/no-problem-closing');
    const exec = within(tools).getByText('exec').closest('tr')!;
    expect(within(exec).getByText('Needs approval')).toBeInTheDocument();
    expect(exec).toHaveTextContent('approval asked by sre-ssh/restart-services, AgentPolicy/team-sre/guardrails/shell-needs-a-person');
    expect(within(within(tools).getByText('query_metrics').closest('tr')!).getByText('Allowed')).toBeInTheDocument();

    const grants = await screen.findByRole('table', { name: 'Grants that apply to team-sre/sre-agent' });
    expect(within(grants).getByText('sre-dynatrace')).toBeInTheDocument();
    expect(within(grants).getByText('sre-ssh')).toBeInTheDocument();
    expect(within(grants).queryByText('sre-github')).not.toBeInTheDocument();
    // The selectors agree with what the operator computed.
    expect(screen.getByText(/Matches the effective permissions the operator computed/)).toBeInTheDocument();

    const budgets = await screen.findByRole('table', { name: 'Budgets that limit sre-agent' });
    expect(within(budgets).getByText('team-monthly')).toBeInTheDocument();
    expect(within(budgets).getByText(/169,600 tokens/)).toBeInTheDocument();
  });

  it('shows a site one policy allows and another denies as denied, naming the policy that denies it', async () => {
    renderView('/policies/team-sre/incident-responder');
    const sites = await screen.findByRole('table', { name: 'Sites team-sre/incident-responder may reach' });
    const gist = within(sites).getByText('gist.github.com').closest('tr')!;
    expect(within(gist).getByText('incident-sites')).toBeInTheDocument();
    expect(within(gist).getByText('Denied by guardrails')).toBeInTheDocument();
    expect(within(within(sites).getByText('api.github.com').closest('tr')!).getByText('Allowed')).toBeInTheDocument();
    const denied = screen.getByRole('table', { name: 'Sites denied to team-sre/incident-responder' });
    const row = within(denied).getByText('gist.github.com').closest('tr')!;
    expect(row).toHaveTextContent('every port');
    expect(row).toHaveTextContent('guardrails');
    expect(row).toHaveTextContent('gist.github.com (incident-sites)');
  });

  it('adds a site for one agent: creates its own policy and binds it, then extends it', async () => {
    const user = userEvent.setup();
    const { kube } = renderView('/policies/team-sre/sre-agent');
    await user.click(await screen.findByRole('button', { name: 'Add a site for this agent only' }));
    let dialog = await screen.findByRole('dialog', { name: 'Add a site for sre-agent' });
    expect(within(dialog).getByText('A policy for this agent alone')).toBeInTheDocument();
    const host = await within(dialog).findByRole('textbox', { name: /^Host/ });
    await user.type(host, 'localhost');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(host).toHaveAccessibleDescription(/single-label names are not valid/);
    await user.clear(host);
    await user.type(host, 'api.pagerduty.com');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText(/kind: AgentPolicy/)).toHaveTextContent('api.pagerduty.com');
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));

    // The policy applies to nobody until it is bound: the binding comes next, filled in.
    dialog = await screen.findByRole('dialog', { name: 'Bind sre-agent-sites' });
    expect(await within(dialog).findByRole('checkbox', { name: 'sre-agent-sites' })).toBeChecked();
    expect(within(dialog).getByRole('radio', { name: /^These agents/ })).toBeChecked();
    expect(await within(dialog).findByRole('checkbox', { name: 'sre-agent' })).toBeChecked();
    expect(within(dialog).getByRole('checkbox', { name: 'docs-agent' })).not.toBeChecked();
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText(/kind: PolicyBinding/)).toHaveTextContent('- sre-agent');
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect((await kube.get<AgentPolicy>(RESOURCES.agentPolicies, 'team-sre', 'sre-agent-sites')).spec).toEqual({
      egress: { allow: [{ hosts: ['api.pagerduty.com'] }] },
    });
    expect((await kube.get<PolicyBinding>(RESOURCES.policyBindings, 'team-sre', 'sre-agent-sites')).spec).toEqual({
      policies: [{ name: 'sre-agent-sites' }],
      agents: ['sre-agent'],
    });
    // The new site is in effect for the agent at once (live lists).
    const sites = await screen.findByRole('table', { name: 'Sites team-sre/sre-agent may reach' });
    expect(await within(sites).findByText('api.pagerduty.com')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Add a site for this agent only' }));
    dialog = await screen.findByRole('dialog', { name: 'Add a site for sre-agent' });
    expect(within(dialog).getByText('Adds to sre-agent-sites')).toBeInTheDocument();
    const rows = await within(dialog).findAllByRole('textbox', { name: /^Host/ });
    expect(rows.map(row => (row as HTMLInputElement).value)).toEqual(['api.pagerduty.com', '']);
    await user.type(rows[1], 'events.pagerduty.com');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    await user.click(within(dialog).getByRole('button', { name: 'Apply changes' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect((await kube.get<AgentPolicy>(RESOURCES.agentPolicies, 'team-sre', 'sre-agent-sites')).spec.egress?.allow).toEqual([
      { hosts: ['api.pagerduty.com', 'events.pagerduty.com'] },
    ]);
  });

  it('binds existing policies to one agent', async () => {
    const user = userEvent.setup();
    const { kube } = renderView('/policies/team-sre/docs-agent');
    await user.click(await screen.findByRole('button', { name: 'Bind a policy to this agent' }));
    const dialog = await screen.findByRole('dialog', { name: 'Bind a policy to docs-agent' });
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText('Choose at least one policy')).toBeInTheDocument();
    await user.click(await within(dialog).findByRole('checkbox', { name: 'incident-sites' }));
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect((await kube.get<PolicyBinding>(RESOURCES.policyBindings, 'team-sre', 'docs-agent-policies')).spec).toEqual({
      policies: [{ name: 'incident-sites' }],
      agents: ['docs-agent'],
    });
    const bound = await screen.findByRole('table', { name: 'Policies bound to team-sre/docs-agent' });
    expect(await within(bound).findByText('incident-sites')).toBeInTheDocument();
  });

  it('warns while typing a site the platform ceiling blocks', async () => {
    const user = userEvent.setup();
    renderView('/policies/team-sre/sre-agent');
    await user.click(await screen.findByRole('button', { name: 'Add a site for this agent only' }));
    const dialog = await screen.findByRole('dialog', { name: 'Add a site for sre-agent' });
    await user.type(await within(dialog).findByRole('textbox', { name: /^Host/ }), 'x.ngrok.io');
    expect(within(dialog).getByText('Blocked by the platform ceiling')).toBeInTheDocument();
    await user.type(within(dialog).getByRole('textbox', { name: /^Ports/ }), '22');
    expect(within(dialog).getByText('Closed by the platform ceiling')).toBeInTheDocument();
  });

  it('grants a tool to one agent alone', async () => {
    const user = userEvent.setup();
    const { kube } = renderView('/policies/team-sre/docs-agent');
    expect(await screen.findByText('No granted tools')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Grant a tool to this agent only' }));
    const dialog = await screen.findByRole('dialog', { name: 'Grant a tool to team-sre/docs-agent' });
    expect(await within(dialog).findByRole('radio', { name: 'Only this agent' })).toBeChecked();
    expect(within(dialog).getByRole('combobox', { name: 'Agent' })).toHaveValue('team-sre/docs-agent');
    await user.selectOptions(within(dialog).getByRole('combobox', { name: /^Connector/ }), 'github-api');
    await user.click(within(dialog).getByRole('button', { name: 'Add to http' }));
    const rule = within(dialog).getByRole('group', { name: 'HTTP 1' });
    await user.type(within(rule).getByRole('textbox', { name: /^Name/ }), 'read-docs');
    await user.type(within(rule).getByRole('textbox', { name: /^Methods/ }), 'GET');
    await user.type(within(rule).getByRole('textbox', { name: /^Paths/ }), '/repos/my-org/docs/**');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    const grant = await kube.get<ConnectorGrant>(RESOURCES.grants, undefined, 'team-sre-docs-agent');
    expect(grant.spec.subjects).toEqual([
      {
        namespaceSelector: { matchLabels: { 'kubernetes.io/metadata.name': 'team-sre' } },
        agentSelector: { matchLabels: { 'agents.tfg.dev/agent': 'docs-agent' } },
      },
    ]);
    // The selectors say it applies, even before the operator has recomputed the agent's permissions.
    const tools = await screen.findByRole('table', { name: 'Grants that apply to team-sre/docs-agent' });
    expect(within(tools).getByText('team-sre-docs-agent')).toBeInTheDocument();
  });

  it('adds a budget for one agent alone', async () => {
    const user = userEvent.setup();
    const { kube } = renderView('/policies/team-sre/incident-responder');
    await user.click(await screen.findByRole('button', { name: 'Add a budget for this agent only' }));
    const dialog = await screen.findByRole('dialog', { name: 'Budget for incident-responder' });
    await user.type(await within(dialog).findByRole('textbox', { name: /Cost \(EUR\)/ }), '1');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect((await kube.get<Budget>(RESOURCES.budgets, 'team-sre', 'incident-responder-budget')).spec).toEqual({
      agentSelector: { matchLabels: { 'agents.tfg.dev/agent': 'incident-responder' } },
      limits: { costEUR: '1' },
    });
  });

  it('disables the shortcuts RBAC does not allow, with the reason', async () => {
    const harness = createHarness();
    harness.kube.forbid('create', RESOURCES.agentPolicies);
    harness.kube.forbid('create', RESOURCES.policyBindings);
    harness.kube.forbid('create', RESOURCES.grants);
    renderView('/policies/team-sre/sre-agent', harness);
    const add = await screen.findByRole('button', { name: 'Add a site for this agent only' });
    await waitFor(() => expect(add).toBeDisabled());
    expect(add).toHaveAttribute('title', 'Your account is not allowed to create agent policies and policy bindings in team-sre');
    expect(screen.getByRole('button', { name: 'Bind a policy to this agent' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Grant a tool to this agent only' })).toBeDisabled();
  });

  it('flags a binding that names a policy that does not exist', async () => {
    const harness = createHarness();
    harness.kube.put(RESOURCES.policyBindings, {
      metadata: { name: 'typo', namespace: 'team-sre' },
      spec: { policies: [{ name: 'gaurdrails' }], agents: ['sre-agent'] },
    } as never);
    renderView('/policies/team-sre/sre-agent', harness);
    expect(await screen.findByText('A binding names a policy that does not exist')).toBeInTheDocument();
    expect(screen.getByText(/gaurdrails: nothing of it applies/)).toBeInTheDocument();
  });
});

describe('Policies, by kind', () => {
  it('filters the grants by the agent they apply to, from their selectors', async () => {
    const user = userEvent.setup();
    renderView('/policies');
    await user.click(await screen.findByRole('button', { name: 'Tools' }));
    const table = await screen.findByRole('table', { name: 'Connector grants' });
    expect(within(table).getAllByRole('row')).toHaveLength(4);
    await user.selectOptions(screen.getByRole('combobox', { name: 'Applies to agent' }), 'team-sre/incident-responder');
    expect(screen.getByRole('region', { name: 'Grants (1 of 3)' })).toBeInTheDocument();
    expect(within(screen.getByRole('table', { name: 'Connector grants' })).getByText('sre-github')).toBeInTheDocument();
    expect(screen.getByText(/Matches the effective permissions/)).toBeInTheDocument();
    await user.selectOptions(screen.getByRole('combobox', { name: 'Applies to agent' }), 'team-sre/docs-agent');
    expect(screen.getByText('No grant applies to team-sre/docs-agent')).toBeInTheDocument();
  });

  it('flags a difference between the selectors and the operator', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    const docs = await harness.kube.get<{ metadata: object; spec: object; status: object }>(RESOURCES.agents, 'team-sre', 'docs-agent');
    harness.kube.put(RESOURCES.agents, {
      ...docs,
      status: { ...docs.status, effectivePermissions: [{ connector: 'github-api', grants: ['sre-github'] }] },
    } as never);
    renderView('/policies', harness);
    await user.click(await screen.findByRole('button', { name: 'Tools' }));
    await user.selectOptions(await screen.findByRole('combobox', { name: 'Applies to agent' }), 'team-sre/docs-agent');
    expect(screen.getByText('The operator sees it differently').closest('.at-notice')).toHaveTextContent(
      "In the agent's effective permissions but not selected by their subjects: sre-github"
    );
  });

  it('lists the agent policies, the bindings that apply them and the platform ceiling', async () => {
    const user = userEvent.setup();
    renderView('/policies');
    await user.click(await screen.findByRole('button', { name: /Agent policies/ }));
    const table = await screen.findByRole('table', { name: 'Agent policies' });
    const docs = within(table).getByText('docs').closest('tr')!;
    expect(within(docs).getByRole('link', { name: 'sre-agent' })).toBeInTheDocument();
    expect(within(docs).getByText('*.wikipedia.org')).toBeInTheDocument();
    const guardrails = within(table).getByText('guardrails').closest('tr')!;
    expect(within(guardrails).getByText('gist.github.com')).toBeInTheDocument();
    expect(within(guardrails).getByText(/Deny · no-problem-closing/)).toBeInTheDocument();
    expect(within(guardrails).getByText(/Approval · shell-needs-a-person/)).toBeInTheDocument();
    const incident = within(table).getByText('incident-sites').closest('tr')!;
    expect(within(incident).getByRole('link', { name: 'incident-responder' })).toBeInTheDocument();
    expect(within(incident).queryByRole('link', { name: 'sre-agent' })).not.toBeInTheDocument();

    const bindings = screen.getByRole('table', { name: 'Policy bindings' });
    expect(within(within(bindings).getByText('responders').closest('tr')!).getByText('agents with role=responder')).toBeInTheDocument();
    expect(within(within(bindings).getByText('team-guardrails').closest('tr')!).getByText('every agent of the namespace')).toBeInTheDocument();
    expect(within(within(bindings).getByText('incident-responder', { selector: 'code' }).closest('tr')!).getByText('agent incident-responder')).toBeInTheDocument();

    const ceiling = screen.getByRole('table', { name: 'Cluster egress policies' });
    expect(within(ceiling).getByText('pastebin.com')).toBeInTheDocument();
    expect(screen.getByText(/Ports that can be opened: 80, 443/)).toBeInTheDocument();
  });

  it('adds a denied site to a policy', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    const patch = vi.spyOn(harness.kube, 'patch');
    renderView('/policies', harness);
    await user.click(await screen.findByRole('button', { name: /Agent policies/ }));
    await user.click(await screen.findByRole('button', { name: 'Edit docs' }));
    const dialog = await screen.findByRole('dialog', { name: 'Edit AgentPolicy docs' });
    await user.click(await within(dialog).findByRole('button', { name: 'Deny sites' }));
    await user.type(within(dialog).getByRole('textbox', { name: /^Denied host/ }), 'en.wikipedia.org');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText(/kind: AgentPolicy/)).toHaveTextContent('en.wikipedia.org');
    await user.click(within(dialog).getByRole('button', { name: 'Apply changes' }));
    await waitFor(() =>
      expect(patch).toHaveBeenCalledWith(RESOURCES.agentPolicies, 'team-sre', 'docs', {
        spec: { egress: { deny: [{ hosts: ['en.wikipedia.org'] }] } },
      })
    );
  });

  it('creates a binding choosing the policies and the agents', async () => {
    const user = userEvent.setup();
    const { kube } = renderView('/policies');
    await user.click(await screen.findByRole('button', { name: /Agent policies/ }));
    await user.click(await screen.findByRole('button', { name: 'New binding' }));
    const dialog = await screen.findByRole('dialog', { name: 'New policy binding' });
    await user.type(await within(dialog).findByRole('combobox', { name: /Namespace/ }), 'team-sre');
    await user.type(within(dialog).getByRole('textbox', { name: /^Name/ }), 'docs-extra');
    await user.click(await within(dialog).findByRole('checkbox', { name: 'docs' }));
    await user.click(within(dialog).getByRole('checkbox', { name: 'incident-sites' }));
    expect(within(dialog).getByRole('radio', { name: /^Every agent of the namespace/ })).toBeChecked();
    await user.click(within(dialog).getByRole('radio', { name: /^These agents/ }));
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText('Choose at least one agent')).toBeInTheDocument();
    await user.click(within(dialog).getByRole('checkbox', { name: 'docs-agent' }));
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect((await kube.get<PolicyBinding>(RESOURCES.policyBindings, 'team-sre', 'docs-extra')).spec).toEqual({
      policies: [{ name: 'docs' }, { name: 'incident-sites' }],
      agents: ['docs-agent'],
    });
  });

  it('changes a binding to every agent of the namespace', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    const patch = vi.spyOn(harness.kube, 'patch');
    renderView('/policies', harness);
    await user.click(await screen.findByRole('button', { name: /Agent policies/ }));
    await user.click(await screen.findByRole('button', { name: 'Edit responders' }));
    const dialog = await screen.findByRole('dialog', { name: 'Edit PolicyBinding responders' });
    expect(await within(dialog).findByRole('radio', { name: /^Agents with these labels/ })).toBeChecked();
    await user.click(within(dialog).getByRole('radio', { name: /^Every agent of the namespace/ }));
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText(/kind: PolicyBinding/)).toHaveTextContent('agentSelector: {}');
    await user.click(within(dialog).getByRole('button', { name: 'Apply changes' }));
    await waitFor(() =>
      expect(patch).toHaveBeenCalledWith(RESOURCES.policyBindings, 'team-sre', 'responders', { spec: { agentSelector: { matchLabels: null } } })
    );
  });

  it('lists the budgets and who they limit', async () => {
    const user = userEvent.setup();
    renderView('/policies');
    await user.click(await screen.findByRole('button', { name: /Budgets/ }));
    const row = within(await screen.findByRole('table', { name: 'Budgets' })).getByText('team-monthly').closest('tr')!;
    expect(within(row).getByText('every agent of the namespace')).toBeInTheDocument();
    expect(within(row).getByText('Deny calls')).toBeInTheDocument();
  });

  it('links the agent page to its policies', async () => {
    renderView('/agents/team-sre/sre-agent');
    const sites = await screen.findByRole('region', { name: 'Allowed sites' });
    expect(within(sites).getByText('docs.nginx.com')).toBeInTheDocument();
    expect(within(sites).getByRole('link', { name: 'Manage the policies of sre-agent' })).toHaveAttribute('href', '#/policies/team-sre/sre-agent');
  });
});
