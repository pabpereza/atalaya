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
import { RESOURCES, ToolApproval } from '../kube/types';
import { createHarness, NOW, renderView } from '../test/harness';

const pendingCard = () => screen.findByRole('article', { name: 'create_maintenance_window' });

describe('Approvals', () => {
  it('queues the pending approvals with tool, arguments and rule', async () => {
    renderView('/approvals');
    const card = await pendingCard();
    expect(within(card).getByText('dynatrace-prod')).toBeInTheDocument();
    expect(within(card).getByText(/"environment": "production"/)).toBeInTheDocument();
    expect(within(card).getByText('sre-dynatrace/short-maintenance-window')).toBeInTheDocument();
    expect(within(card).getByText(/Expires in/)).toBeInTheDocument();
    expect(within(card).getByRole('link', { name: 'team-sre/sre-agent-x7k2p' })).toBeInTheDocument();
    // Decided approvals are not in the queue.
    expect(screen.queryByRole('article', { name: 'exec' })).not.toBeInTheDocument();
  });

  it('approves with a comment by patching spec.decision', async () => {
    const user = userEvent.setup();
    const { kube } = renderView('/approvals');
    const patch = vi.spyOn(kube, 'patch');
    await user.click(await within(await pendingCard()).findByRole('button', { name: 'Approve' }));
    const dialog = await screen.findByRole('dialog', { name: 'Approve create_maintenance_window?' });
    await user.type(within(dialog).getByRole('textbox', { name: /Comment/ }), 'ok, short window');
    await user.click(within(dialog).getByRole('button', { name: 'Approve' }));

    await waitFor(() =>
      expect(patch).toHaveBeenCalledWith(RESOURCES.approvals, 'team-sre', 'approve-maintenance-window', {
        spec: { decision: 'Approved', comment: 'ok, short window' },
      })
    );
    // The watch delivers the change: the card leaves the queue.
    await waitFor(() => expect(screen.queryByRole('article', { name: 'create_maintenance_window' })).not.toBeInTheDocument());
    expect(screen.getByText('Nothing is waiting for approval')).toBeInTheDocument();
  });

  it('rejects without a comment', async () => {
    const user = userEvent.setup();
    const { kube } = renderView('/approvals');
    await user.click(await within(await pendingCard()).findByRole('button', { name: 'Reject' }));
    await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Reject' }));
    await waitFor(async () => {
      const approval = await kube.get<ToolApproval>(RESOURCES.approvals, 'team-sre', 'approve-maintenance-window');
      expect(approval.spec).toMatchObject({ decision: 'Rejected' });
      expect(approval.spec.comment).toBeUndefined();
    });
  });

  it('disables the decision and explains it when RBAC does not allow approving', async () => {
    const harness = createHarness();
    harness.kube.forbid('patch', RESOURCES.approvals);
    renderView('/approvals', harness);
    const card = await pendingCard();
    await waitFor(() => expect(within(card).getByRole('button', { name: 'Approve' })).toBeDisabled());
    expect(within(card).getByRole('button', { name: 'Reject' })).toBeDisabled();
    expect(within(card).getByRole('note')).toHaveTextContent('not allowed to decide approvals in team-sre');
  });

  it('explains a denial that only the API server knows about', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    harness.kube.forbid('patch', RESOURCES.approvals);
    // The access review says yes (it can be stale); the API server has the last word.
    vi.spyOn(harness.kube, 'canI').mockResolvedValue(true);
    renderView('/approvals', harness);
    await user.click(await within(await pendingCard()).findByRole('button', { name: 'Approve' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Approve' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('Your account is not allowed to approve this call');
    expect(screen.getByRole('dialog')).toBeInTheDocument();
  });

  it('shows a new request as soon as it is created, and the decided ones on demand', async () => {
    const user = userEvent.setup();
    const { kube } = renderView('/approvals');
    await pendingCard();
    act(() =>
      kube.put(RESOURCES.approvals, {
        metadata: { name: 'second', namespace: 'team-sre' },
        spec: {
          session: 'sre-agent-b81fd',
          agent: 'sre-agent',
          connector: 'ssh-staging',
          tool: 'exec',
          arguments: '{"binary":"df"}',
          rule: { grant: 'sre-ssh', name: 'disk' },
          expiresAt: new Date(NOW + 60e3 * 5).toISOString(),
        },
      })
    );
    expect(await within(screen.getByRole('list', { name: 'Pending approvals' })).findByRole('article', { name: 'exec' })).toBeInTheDocument();

    await user.click(screen.getByRole('checkbox', { name: /Show decided/ }));
    const decided = within(screen.getByRole('list', { name: 'Decided approvals' })).getByRole('article', { name: 'exec' });
    expect(within(decided).getByText('Approved')).toBeInTheDocument();
    expect(within(decided).getByText('ok for staging')).toBeInTheDocument();
    expect(within(decided).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument();
  });

  it('treats a request past its deadline as expired', async () => {
    const harness = createHarness({ seed: false });
    harness.kube.put(RESOURCES.approvals, {
      metadata: { name: 'late', namespace: 'team-sre' },
      spec: { session: 's', agent: 'a', connector: 'c', tool: 'late_tool', expiresAt: new Date(NOW - 1000).toISOString() },
    });
    renderView('/approvals', harness);
    expect(await screen.findByText('Nothing is waiting for approval')).toBeInTheDocument();
  });
});
