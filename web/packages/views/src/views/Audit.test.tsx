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
import { createMockBffClient, createUnavailableBffClient } from '../bff/mock';
import { AuditEntry, AuditParams, BffForbiddenError } from '../bff/types';
import { createHarness, NOW, renderView } from '../test/harness';
import { AUDIT_ACTIONS, auditParams, narrow, NO_FILTER, sessionOf } from './Audit';

const trail = () => screen.getByRole('table', { name: 'Audit trail' });
const records = () => within(trail()).getAllByRole('row').length - 1;

const entry = (over: Partial<AuditEntry>): AuditEntry => ({
  id: '1',
  time: '2026-12-01T10:00:00Z',
  actor: { type: 'agent', name: 'team-sre/sre-agent' },
  action: 'tool.call',
  ...over,
});

/** The simulated trail, served in pages of `size` whatever the view asks for. */
function paged(size: number) {
  const harness = createHarness();
  const audit = harness.bff.audit.bind(harness.bff);
  const spy = vi.fn((params?: AuditParams) => audit({ ...params, limit: size }));
  harness.bff.audit = spy;
  return { harness, spy };
}

describe('auditParams', () => {
  it('sends only typed parameters of the API, and nothing for an empty filter', () => {
    expect(auditParams(NO_FILTER, '', '24h')).toEqual({ range: '24h', limit: 50 });
    expect(
      auditParams({ action: 'egress.connect', decision: 'deny', actor: ' team-sre/docs-agent ', session: '', text: ' pastebin ' }, 'team-sre', '7d')
    ).toEqual({ namespace: 'team-sre', range: '7d', action: 'egress.connect', decision: 'deny', actor: 'team-sre/docs-agent', q: 'pastebin', limit: 50 });
  });

  it('asks for a session by its name in the text parameter, which is what the API has for it', () => {
    expect(auditParams({ ...NO_FILTER, session: 'sre-agent-1003', text: 'ssh' }, '', '24h').q).toBe('sre-agent-1003');
  });

  it('offers the actions the API documents, each once', () => {
    const actions = AUDIT_ACTIONS.flatMap(group => group.actions.map(([action]) => action));
    expect(new Set(actions).size).toBe(actions.length);
    expect(actions).toEqual(expect.arrayContaining(['tool.call', 'egress.connect', 'approval.approve', 'credential.use', 'message.send', 'session.cancel', 'model.call', 'model.usage']));
  });
});

describe('narrow', () => {
  const entries = [
    entry({ id: '1', session: 's-1', message: 'ssh-staging/exec' }),
    entry({ id: '2', session: 's-10', message: 'mentions s-1 only in its text' }),
    entry({ id: '3', action: 'session.cancel', resource: { kind: 'AgentSession', namespace: 'team-sre', name: 's-1' } }),
    entry({ id: '4', session: 's-1', message: 'docs.nginx.com:443' }),
  ];

  it('keeps the records of exactly that session', () => {
    expect(narrow(entries, NO_FILTER)).toHaveLength(4);
    expect(narrow(entries, { ...NO_FILTER, session: 's-1' }).map(e => e.id)).toEqual(['1', '3', '4']);
  });

  it('applies the text itself when the request carried the session instead', () => {
    expect(narrow(entries, { ...NO_FILTER, session: 's-1', text: 'SSH' }).map(e => e.id)).toEqual(['1']);
  });
});

describe('sessionOf', () => {
  it('finds the session and its namespace from the record', () => {
    expect(sessionOf(entry({ session: 's-1' }), '')).toEqual({ name: 's-1', namespace: 'team-sre' });
    expect(sessionOf(entry({ actor: { type: 'user', name: 'maria@example.com' }, resource: { kind: 'AgentSession', namespace: 'ns', name: 's-2' } }), '')).toEqual({ name: 's-2', namespace: 'ns' });
    expect(sessionOf(entry({ actor: { type: 'user', name: 'maria@example.com' }, session: 's-3' }), 'chosen')).toEqual({ name: 's-3', namespace: 'chosen' });
    // No namespace anywhere: the name, and no link.
    expect(sessionOf(entry({ actor: { type: 'user', name: 'maria@example.com' }, session: 's-3' }), '')).toEqual({ name: 's-3', namespace: undefined });
    expect(sessionOf(entry({}), 'chosen')).toBeUndefined();
  });
});

describe('Audit', () => {
  it('lists the trail with who, what, the decision and a link to the session', async () => {
    const harness = createHarness();
    const audit = vi.spyOn(harness.bff, 'audit');
    renderView('/audit', harness);
    await screen.findByRole('table', { name: 'Audit trail' });
    expect(records()).toBe(42); // one page
    expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument();
    expect(screen.getByText('42 records loaded, newest first')).toBeInTheDocument();
    expect(audit).toHaveBeenLastCalledWith({ range: '24h', limit: 50 });

    const row = within(trail()).getAllByRole('row')[1];
    expect(within(row).getByText('team-sre/incident-responder')).toBeInTheDocument();
    expect(within(row).getByText('Tool call')).toBeInTheDocument();
    expect(within(row).getByText('Approval required')).toBeInTheDocument();
    expect(within(row).getByRole('link', { name: 'incident-responder-1000' })).toHaveAttribute('href', '#/sessions/team-sre/incident-responder-1000');
  });

  it('filters by event, decision, actor and text with the parameters of the API', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    const audit = vi.spyOn(harness.bff, 'audit');
    renderView('/audit', harness);
    await screen.findByRole('table', { name: 'Audit trail' });

    await user.selectOptions(screen.getByRole('combobox', { name: 'Event' }), 'egress.connect');
    await user.selectOptions(screen.getByRole('combobox', { name: 'Decision' }), 'deny');
    await user.type(screen.getByRole('combobox', { name: 'Agent or user' }), 'docs-agent');
    // Nothing is asked until the filter is applied.
    expect(audit).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole('button', { name: 'Apply' }));
    await waitFor(() => expect(audit).toHaveBeenLastCalledWith({ range: '24h', limit: 50, action: 'egress.connect', decision: 'deny', actor: 'docs-agent' }));
    await waitFor(() => expect(within(trail()).queryByText('Tool call')).not.toBeInTheDocument());
    expect(records()).toBeGreaterThan(0);
    for (const row of within(trail()).getAllByRole('row').slice(1)) {
      expect(row).toHaveTextContent('team-sre/docs-agent');
      expect(row).toHaveTextContent('Denied');
    }

    // The text field submits with Enter; Clear goes back to everything.
    await user.clear(screen.getByRole('combobox', { name: 'Agent or user' }));
    await user.selectOptions(screen.getByRole('combobox', { name: 'Event' }), '');
    await user.selectOptions(screen.getByRole('combobox', { name: 'Decision' }), '');
    await user.type(screen.getByRole('searchbox', { name: 'Text' }), 'approval.approve{Enter}');
    await waitFor(() => expect(records()).toBe(1));
    expect(audit).toHaveBeenLastCalledWith({ range: '24h', limit: 50, q: 'approval.approve' });
    expect(within(trail()).getByText('maria@example.com')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Clear' }));
    await waitFor(() => expect(records()).toBe(42));
    expect(screen.getByRole('searchbox', { name: 'Text' })).toHaveValue('');
  });

  it('asks again when the period or the namespace changes', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    const audit = vi.spyOn(harness.bff, 'audit');
    renderView('/audit', harness);
    await screen.findByRole('table', { name: 'Audit trail' });
    await user.selectOptions(screen.getByRole('combobox', { name: 'Period' }), '7d');
    await waitFor(() => expect(audit).toHaveBeenLastCalledWith({ range: '7d', limit: 50 }));
    await user.selectOptions(await screen.findByRole('combobox', { name: 'Namespace' }), 'team-sre');
    await waitFor(() => expect(audit).toHaveBeenLastCalledWith({ namespace: 'team-sre', range: '7d', limit: 50 }));
  });

  it('suggests the agents of the cluster for the actor', async () => {
    const { container } = renderView('/audit');
    await waitFor(() =>
      expect([...container.querySelectorAll('datalist option')].map(option => option.getAttribute('value'))).toContain('team-sre/sre-agent')
    );
  });

  it('loads the trail page by page with the token of the previous page', async () => {
    const user = userEvent.setup();
    const { harness, spy } = paged(15);
    renderView('/audit', harness);
    await screen.findByRole('table', { name: 'Audit trail' });
    expect(records()).toBe(15);
    expect(screen.getByText('15 records loaded, newest first; there are more')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Load more' }));
    await waitFor(() => expect(records()).toBe(30));
    expect(spy).toHaveBeenLastCalledWith({ range: '24h', limit: 50, continue: '15' });
    await user.click(screen.getByRole('button', { name: 'Load more' }));
    await waitFor(() => expect(records()).toBe(42));
    // The last page carries no token: nothing more to ask for.
    expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument();
    // No record twice.
    const times = within(trail()).getAllByRole('row').slice(1).map(row => row.textContent);
    expect(new Set(times).size).toBe(42);
  });

  it('keeps what is loaded when a further page fails, and says so', async () => {
    const user = userEvent.setup();
    const { harness, spy } = paged(15);
    renderView('/audit', harness);
    await screen.findByRole('table', { name: 'Audit trail' });
    spy.mockImplementationOnce(async () => {
      throw new Error('gateway timeout');
    });
    await user.click(screen.getByRole('button', { name: 'Load more' }));
    expect(await screen.findByText('Could not load more records')).toBeInTheDocument();
    expect(screen.getByText('gateway timeout')).toBeInTheDocument();
    expect(records()).toBe(15);
    await user.click(screen.getByRole('button', { name: 'Load more' }));
    await waitFor(() => expect(records()).toBe(30));
    expect(screen.queryByText('Could not load more records')).not.toBeInTheDocument();
  });

  it('drops the answer to a filter that is no longer the one on screen', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    const audit = harness.bff.audit.bind(harness.bff);
    let release: (() => void) | undefined;
    harness.bff.audit = async params => {
      // The answer to the first filter arrives after the second one was applied.
      if (params?.q === 'slow') await new Promise<void>(resolve => (release = resolve));
      return audit(params);
    };
    renderView('/audit', harness);
    await screen.findByRole('table', { name: 'Audit trail' });
    const text = screen.getByRole('searchbox', { name: 'Text' });
    await user.type(text, 'slow{Enter}');
    await user.clear(text);
    await user.type(text, 'approval.approve{Enter}');
    await waitFor(() => expect(records()).toBe(1));
    release?.();
    await new Promise(resolve => setTimeout(resolve, 20));
    expect(records()).toBe(1);
    expect(within(trail()).getByText('maria@example.com')).toBeInTheDocument();
  });

  it('opens a record with its rule and its trace, and narrows the trail to its session', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    const audit = vi.spyOn(harness.bff, 'audit');
    renderView('/audit', harness);
    await screen.findByRole('table', { name: 'Audit trail' });

    const open = within(trail()).getAllByRole('button', { name: /^Details of the record/ })[0];
    expect(open).toHaveAccessibleName(/tool\.call by team-sre\/incident-responder$/);
    await user.click(open);
    const dialog = screen.getByRole('dialog', { name: 'Audit record' });
    expect(within(dialog).getByText('sre-dynatrace/short-maintenance-window')).toBeInTheDocument();
    // The whole trace identifier, not a part of it.
    expect(within(dialog).getByText('4bf92f3577b34da6a3ce929d0e0e4700')).toBeInTheDocument();
    expect(within(dialog).getByText('aud-dec-0')).toBeInTheDocument();
    expect(within(dialog).getByText('Approval required')).toBeInTheDocument();
    expect(within(dialog).getByRole('link', { name: 'incident-responder-1000' })).toHaveAttribute('href', '#/sessions/team-sre/incident-responder-1000');

    await user.click(within(dialog).getByRole('button', { name: 'Only this session' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Session' })).toHaveValue('incident-responder-1000');
    await waitFor(() => expect(audit).toHaveBeenLastCalledWith({ range: '24h', limit: 50, q: 'incident-responder-1000' }));
    await waitFor(() => expect(records()).toBe(1));

    // Escape closes the record and gives the focus back to its button.
    const again = within(trail()).getByRole('button', { name: /^Details of the record/ });
    await user.click(again);
    await user.keyboard('{Escape}');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(again).toHaveFocus();
  });

  it('says what a record without a decision, a rule or a trace does not have', async () => {
    const user = userEvent.setup();
    renderView('/audit');
    await screen.findByRole('table', { name: 'Audit trail' });
    await user.type(screen.getByRole('searchbox', { name: 'Text' }), 'session.create{Enter}');
    await waitFor(() => expect(records()).toBe(1));
    await user.click(within(trail()).getByRole('button', { name: /^Details of the record/ }));
    const dialog = screen.getByRole('dialog', { name: 'Audit record' });
    expect(within(dialog).getByText('Not a decision')).toBeInTheDocument();
    expect(within(dialog).getByText('No trace recorded')).toBeInTheDocument();
    // The record is about a session: that is the session it links to.
    expect(within(dialog).getByRole('link', { name: 'sre-agent-1003' })).toHaveAttribute('href', '#/sessions/team-sre/sre-agent-1003');
  });

  it('keeps only the records of the session when the text search finds its name elsewhere', async () => {
    const user = userEvent.setup();
    const bff = createMockBffClient({ now: NOW });
    const audit = bff.audit.bind(bff);
    bff.audit = async params => {
      const page = await audit(params);
      // A record of another session that only mentions this one.
      return { ...page, items: [...page.items, entry({ id: 'other', session: 'sre-agent-10030', message: 'follows sre-agent-1003' })] };
    };
    renderView('/audit', createHarness({ bff }));
    await screen.findByRole('table', { name: 'Audit trail' });
    await user.type(screen.getByRole('textbox', { name: 'Session' }), 'sre-agent-1003{Enter}');
    await waitFor(() => expect(screen.getByText(/^\d+ of \d+ records loaded/)).toBeInTheDocument());
    expect(within(trail()).queryByText('follows sre-agent-1003')).not.toBeInTheDocument();
    expect(records()).toBeGreaterThan(0);
  });

  it('says so when nothing matches, with a way back', async () => {
    const user = userEvent.setup();
    renderView('/audit');
    await screen.findByRole('table', { name: 'Audit trail' });
    await user.type(screen.getByRole('searchbox', { name: 'Text' }), 'nothing-like-this{Enter}');
    expect(await screen.findByText('No record matches the filter')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Clear the filter' }));
    await waitFor(() => expect(records()).toBe(42));
  });

  it('degrades without the BFF, and explains a refusal', async () => {
    renderView('/audit', createHarness({ bff: createUnavailableBffClient() }));
    expect(await screen.findByText('No audit trail yet')).toBeInTheDocument();

    const bff = createMockBffClient({ now: NOW });
    bff.audit = async () => {
      throw new BffForbiddenError('forbidden', 403);
    };
    renderView('/audit', createHarness({ bff }));
    expect(await screen.findByText('Your account cannot read the audit trail')).toBeInTheDocument();
  });
});
