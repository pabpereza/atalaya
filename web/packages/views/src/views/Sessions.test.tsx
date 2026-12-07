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

import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { createMockBffClient, createUnavailableBffClient } from '../bff/mock';
import { BffClient, ConversationEvent, StreamHandlers } from '../bff/types';
import { AgentSession, RESOURCES } from '../kube/types';
import { createHarness, NOW, renderView } from '../test/harness';

describe('Sessions list', () => {
  it('lists the sessions with their phase', async () => {
    renderView('/sessions');
    const row = (await screen.findByRole('link', { name: 'sre-agent-x7k2p' })).closest('tr')!;
    expect(within(row).getByText('Awaiting approval')).toBeInTheDocument();
    // From status.pendingApprovals, which the operator mirrors from the undecided approvals.
    expect(within(row).getByText('1 approval: create_maintenance_window')).toBeInTheDocument();
    expect(screen.getByText('5 of 5 sessions')).toBeInTheDocument();
    expect(screen.getByText('Live')).toBeInTheDocument();
  });

  it('updates live when a session appears or changes phase, without reloading', async () => {
    const { kube } = renderView('/sessions');
    await screen.findByRole('link', { name: 'sre-agent-b81fd' });

    act(() =>
      kube.put(RESOURCES.sessions, {
        metadata: { name: 'fresh-one', namespace: 'team-sre' },
        spec: { agent: 'sre-agent' },
        status: { phase: 'Pending' },
      })
    );
    const row = (await screen.findByRole('link', { name: 'fresh-one' })).closest('tr')!;
    expect(within(row).getByText('Pending')).toBeInTheDocument();

    act(() =>
      kube.put(RESOURCES.sessions, {
        metadata: { name: 'fresh-one', namespace: 'team-sre' },
        spec: { agent: 'sre-agent' },
        status: { phase: 'Working' },
      })
    );
    await waitFor(() => expect(within(row).getByText('Working')).toBeInTheDocument());
  });

  it('filters the sessions that need attention', async () => {
    renderView('/sessions');
    await screen.findByRole('link', { name: 'sre-agent-b81fd' });
    await userEvent.click(screen.getByRole('checkbox', { name: /Need attention \(3\)/ }));
    expect(screen.queryByRole('link', { name: 'sre-agent-b81fd' })).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'sre-agent-x7k2p' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'incident-responder-q2m4z' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'incident-responder-f00d1' })).toBeInTheDocument();
  });

  it('explains an RBAC denial instead of showing an empty list', async () => {
    const harness = createHarness();
    harness.kube.forbid('list', RESOURCES.sessions);
    renderView('/sessions', harness);
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('Your account is not allowed to list sessions');
    expect(alert).toHaveTextContent('cannot list resource "agentsessions"');
    expect(screen.queryByText('No sessions')).not.toBeInTheDocument();
  });

  it('creates a session from a form generated from the CRD schema', async () => {
    const user = userEvent.setup();
    const { kube, visited } = renderView('/sessions');
    await screen.findByRole('link', { name: 'sre-agent-b81fd' });
    await user.selectOptions(screen.getByRole('combobox', { name: 'Namespace' }), 'team-sre');
    await user.click(screen.getByRole('button', { name: 'New session' }));

    const dialog = await screen.findByRole('dialog', { name: 'New session' });
    // The agent field offers the agents of the namespace; the description comes from the schema.
    const agent = await within(dialog).findByRole('combobox', { name: /Agent/ });
    expect(within(agent).getByRole('option', { name: 'incident-responder' })).toBeInTheDocument();
    expect(within(dialog).getByText(/MaxDuration ends the session/)).toBeInTheDocument();

    // Cancelling is not something to create a session with.
    expect(within(dialog).queryByRole('checkbox', { name: /Cancel requested/ })).not.toBeInTheDocument();

    // The schema says the agent is required.
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText('Required')).toBeInTheDocument();
    await waitFor(() => expect(agent).toHaveFocus());

    await user.selectOptions(agent, 'sre-agent');
    await user.type(within(dialog).getByRole('textbox', { name: /First message/ }), 'Check the disks');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));

    // The review replaces the form; nothing is sent before the user has seen the object.
    expect(agent).not.toBeVisible();
    expect(within(dialog).getByText(/kind: AgentSession/)).toHaveTextContent('agent: sre-agent');
    expect((await kube.list<AgentSession>(RESOURCES.sessions, 'team-sre')).items.some(s => s.spec.input === 'Check the disks')).toBe(false);
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(visited).toHaveLength(1));
    expect(visited[0]).toMatch(/^\/sessions\/team-sre\/sre-agent-/);
    const list = await kube.list<AgentSession>(RESOURCES.sessions, 'team-sre');
    const created = list.items.find(s => s.spec.input === 'Check the disks');
    expect(created?.spec).toEqual({ agent: 'sre-agent', input: 'Check the disks' });
  });

  it('explains why a session could not be created', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    harness.kube.forbid('create', RESOURCES.sessions);
    renderView('/agents/team-sre/sre-agent', harness);
    await user.click(await screen.findByRole('button', { name: 'New session' }));
    const dialog = await screen.findByRole('dialog', { name: 'New session' });
    await user.click(await within(dialog).findByRole('button', { name: 'Review YAML' }));
    await user.click(await within(dialog).findByRole('button', { name: 'Create' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('Your account is not allowed to create the session');
  });
});

describe('Session detail', () => {
  const path = '/sessions/team-sre/sre-agent-x7k2p';

  it('shows the conversation, the tool events and the waiting state', async () => {
    renderView(path);
    const log = await screen.findByRole('log', { name: 'Conversation' });
    expect(await within(log).findByText('Why is checkout latency high since 10:00?')).toBeInTheDocument();
    expect(within(log).getByText(/Response time tripled/)).toBeInTheDocument();
    expect(within(log).getByText('Succeeded')).toBeInTheDocument();
    expect(within(log).getByText('Waiting for approval')).toBeInTheDocument();
    expect(screen.getAllByText('Awaiting approval').length).toBeGreaterThan(0);
    // Timeline on the side.
    expect(screen.getByText('Session created')).toBeInTheDocument();
  });

  it('lets the user approve the pending call inside the conversation', async () => {
    const user = userEvent.setup();
    const { kube } = renderView(path);
    const log = await screen.findByRole('log', { name: 'Conversation' });
    const card = await within(log).findByRole('article', { name: 'create_maintenance_window' });
    expect(within(card).getByText(/"durationMinutes": 30/)).toBeInTheDocument();
    await user.click(await within(card).findByRole('button', { name: 'Approve' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Approve' }));
    await waitFor(async () => {
      const approval = await kube.get<{ spec: { decision?: string } }>(RESOURCES.approvals, 'team-sre', 'approve-maintenance-window');
      expect(approval.spec.decision).toBe('Approved');
    });
    await waitFor(() => expect(within(card).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument());
  });

  it('keeps the approval card, and the focus on it, when the conversation catches up with the held call', async () => {
    // The ToolApproval can arrive from Kubernetes before the conversation mentions the call: the card is
    // shown on its own at first, and moves under the call when its event arrives.
    const base = createMockBffClient({ now: NOW, replyDelayMs: 0 });
    let held: ConversationEvent | undefined;
    let stream: StreamHandlers<ConversationEvent> | undefined;
    const bff: BffClient = {
      ...base,
      async conversation(namespace, session) {
        const events = await base.conversation(namespace, session);
        held = events.find(e => e.type === 'tool' && e.approval);
        return events.filter(e => e !== held);
      },
      streamConversation(namespace, session, after, handlers) {
        stream = handlers;
        return base.streamConversation(namespace, session, after, handlers);
      },
    };
    renderView(path, createHarness({ bff }));
    const log = await screen.findByRole('log', { name: 'Conversation' });
    const card = await within(log).findByRole('article', { name: 'create_maintenance_window' });
    const approve = await within(card).findByRole('button', { name: 'Approve' });
    act(() => approve.focus());
    await waitFor(() => expect(stream).toBeDefined());
    act(() => stream!.onEvent(held!));
    expect(await within(log).findByText('Waiting for approval')).toBeInTheDocument();
    expect(within(log).getByRole('article', { name: 'create_maintenance_window' })).toBe(card);
    expect(approve).toHaveFocus();
  });

  it('sends a message and shows the answer as it arrives', async () => {
    const user = userEvent.setup();
    // A session that waits for the user: the one that waits for an approval takes no message.
    renderView('/sessions/team-sre/incident-responder-q2m4z');
    const box = await screen.findByRole('textbox', { name: 'Message to the agent' });
    await waitFor(() => expect(box).toBeEnabled());
    await user.type(box, 'Roll it back');
    await user.click(screen.getByRole('button', { name: 'Send' }));
    const log = screen.getByRole('log', { name: 'Conversation' });
    expect(await within(log).findByText('Roll it back')).toBeInTheDocument();
    expect(await within(log).findByText(/Understood: "Roll it back"/)).toBeInTheDocument();
    expect(box).toHaveValue('');
  });

  it('takes no message while the session waits for an approval, and says why', async () => {
    renderView(path);
    const box = await screen.findByRole('textbox', { name: 'Message to the agent' });
    await waitFor(() => expect(box).toBeDisabled());
    expect(screen.getByText(/waiting for an approval: decide it above/)).toBeInTheDocument();
  });

  it('degrades when the BFF serves no conversation: Kubernetes state and approvals stay usable', async () => {
    renderView(path, createHarness({ bff: createUnavailableBffClient() }));
    expect(await screen.findByText('The conversation is not available')).toBeInTheDocument();
    const log = screen.getByRole('log', { name: 'Conversation' });
    // The first message comes from the AgentSession itself.
    expect(within(log).getByText('Why is checkout latency high since 10:00?')).toBeInTheDocument();
    expect(await within(log).findByRole('article', { name: 'create_maintenance_window' })).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Message to the agent' })).toBeDisabled();
    expect(screen.getByText('The console backend cannot be reached: messages cannot be sent.')).toBeInTheDocument();
  });

  it('shows what the session waits for from its status when the approvals cannot be read', async () => {
    const harness = createHarness();
    harness.kube.forbid('list', RESOURCES.approvals);
    renderView(path, harness);
    const log = await screen.findByRole('log', { name: 'Conversation' });
    // status.pendingApprovals names the call; without the ToolApproval there is nothing to decide.
    await waitFor(() => expect(within(log).getAllByText('create_maintenance_window').length).toBeGreaterThan(0));
    expect(within(log).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument();
    expect(within(log).getAllByText('Waiting for approval').length).toBeGreaterThan(0);
  });

  it('cancels through the BFF', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    const cancel = vi.spyOn(harness.bff, 'cancelSession');
    renderView(path, harness);
    await user.click(await screen.findByRole('button', { name: 'Cancel session' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Cancel session' }));
    await waitFor(() => expect(cancel).toHaveBeenCalledWith('team-sre', 'sre-agent-x7k2p'));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });

  it('cancels declaratively (spec.cancelRequested) when the BFF is not there, and keeps the session', async () => {
    const user = userEvent.setup();
    const harness = createHarness({ bff: createUnavailableBffClient() });
    renderView(path, harness);
    await user.click(await screen.findByRole('button', { name: 'Cancel session' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Cancel session' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    const session = await harness.kube.get<AgentSession>(RESOURCES.sessions, 'team-sre', 'sre-agent-x7k2p');
    expect(session.spec.cancelRequested).toBe(true);
    // The session is still there, cancelled, and nothing navigated away.
    expect(await screen.findByText('Cancelled')).toBeInTheDocument();
    expect(harness.visited).toEqual([]);
  });

  it('explains it when RBAC does not let the user cancel', async () => {
    const user = userEvent.setup();
    const harness = createHarness({ bff: createUnavailableBffClient() });
    harness.kube.forbid('patch', RESOURCES.sessions);
    renderView(path, harness);
    await user.click(await screen.findByRole('button', { name: 'Cancel session' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Cancel session' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('Your account is not allowed to cancel the session');
  });

  it('deletes a session only as a separate, confirmed action', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    renderView(path, harness);
    await user.click(await screen.findByRole('button', { name: 'Delete session' }));
    const dialog = await screen.findByRole('dialog', { name: /Delete AgentSession sre-agent-x7k2p/ });
    expect(dialog).toHaveTextContent('To end a session and keep it, cancel it instead');
    await harness.kube.get(RESOURCES.sessions, 'team-sre', 'sre-agent-x7k2p');
    await user.click(within(dialog).getByRole('button', { name: 'Delete sre-agent-x7k2p' }));
    await waitFor(() => expect(harness.visited).toEqual(['/sessions']));
    await expect(harness.kube.get(RESOURCES.sessions, 'team-sre', 'sre-agent-x7k2p')).rejects.toMatchObject({ status: 404 });
  });

  it('disables sending, cancelling and deleting for a read-only user, and says why', async () => {
    const harness = createHarness();
    for (const verb of ['update', 'patch', 'delete']) harness.kube.forbid(verb, RESOURCES.sessions);
    renderView('/sessions/team-sre/incident-responder-q2m4z', harness);
    await waitFor(() => expect(screen.getByRole('button', { name: 'Cancel session' })).toBeDisabled());
    expect(screen.getByRole('button', { name: 'Delete session' })).toBeDisabled();
    expect(screen.getByRole('textbox', { name: 'Message to the agent' })).toBeDisabled();
    expect(screen.getByText(/not allowed to talk to this session: it needs “update” on agentsessions/)).toBeInTheDocument();
  });

  it('does not let a finished session be cancelled or written to', async () => {
    renderView('/sessions/team-sre/sre-agent-m3n9a');
    expect(await screen.findByRole('button', { name: 'Cancel session' })).toBeDisabled();
    expect(screen.getByRole('textbox', { name: 'Message to the agent' })).toBeDisabled();
    expect(screen.getByText(/The session is completed/)).toBeInTheDocument();
  });

  it('says so when the session does not exist', async () => {
    renderView('/sessions/team-sre/nope');
    expect(await screen.findByText('Session not found')).toBeInTheDocument();
  });
});

describe('live list without streaming', () => {
  it('falls back to polling instead of spinning when watches end at once', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const harness = createHarness();
      const list = vi.spyOn(harness.kube, 'list');
      // A proxy that buffers or closes streams: every watch ends immediately.
      vi.spyOn(harness.kube, 'watch').mockImplementation((_r, _n, _v, handlers) => {
        queueMicrotask(() => handlers.onExpired());
        return () => undefined;
      });
      renderView('/sessions', harness);
      await screen.findByRole('link', { name: 'sre-agent-b81fd' });
      const before = list.mock.calls.length;
      await act(() => vi.advanceTimersByTimeAsync(1000));
      expect(list.mock.calls.length).toBe(before); // no hot loop

      act(() => harness.kube.put(RESOURCES.sessions, { metadata: { name: 'polled', namespace: 'team-sre' }, spec: { agent: 'sre-agent' } }));
      await act(() => vi.advanceTimersByTimeAsync(5000));
      expect(await screen.findByRole('link', { name: 'polled' })).toBeInTheDocument();
    } finally {
      vi.useRealTimers();
    }
  });
});
