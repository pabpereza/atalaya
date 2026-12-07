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

import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { AgentSchedule, RESOURCES } from '../kube/types';
import { createHarness, renderView } from '../test/harness';
import { explainReady, systemPrompt } from './Schedules';

describe('Schedules', () => {
  it('lists the schedules: agent, when in words, next and last run, state and readiness', async () => {
    renderView('/schedules');
    const table = await screen.findByRole('table', { name: 'Schedules' });
    const row = within(table).getByRole('link', { name: 'checkout-morning-report' }).closest('tr')!;
    expect(within(row).getByRole('link', { name: 'sre-agent' })).toHaveAttribute('href', '#/agents/team-sre/sre-agent');
    expect(within(row).getByText('Every Monday to Friday at 08:00')).toBeInTheDocument();
    expect(within(row).getByText('0 8 * * 1-5')).toBeInTheDocument();
    expect(within(row).getByText('in 22h')).toBeInTheDocument();
    expect(within(row).getByRole('link', { name: 'sre-agent-m3n9a' })).toBeInTheDocument();
    expect(within(row).getByText('Active')).toBeInTheDocument();
    const suspended = within(table).getByRole('link', { name: 'weekly-dependency-review' }).closest('tr')!;
    expect(within(suspended).getByText('Suspended')).toBeInTheDocument();
    expect(within(suspended).getByText('never')).toBeInTheDocument();
  });

  it('shows a schedule with the sessions it created, and suspends and resumes it', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    const patch = vi.spyOn(harness.kube, 'patch');
    renderView('/schedules/team-sre/checkout-morning-report', harness);
    const runs = await screen.findByRole('region', { name: 'Runs (1)' });
    // The sessions carry the label agents.tfg.dev/schedule=<name>.
    expect(within(runs).getByRole('link', { name: 'sre-agent-m3n9a' })).toHaveAttribute('href', '#/sessions/team-sre/sre-agent-m3n9a');
    expect(screen.getByText(/Summarise the checkout errors/)).toBeInTheDocument();
    expect(screen.getByText('Skip a run while the previous one is still going')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Suspend' }));
    expect(patch).toHaveBeenCalledWith(RESOURCES.schedules, 'team-sre', 'checkout-morning-report', { spec: { suspend: true } });
    await user.click(await screen.findByRole('button', { name: 'Resume' }));
    expect(patch).toHaveBeenLastCalledWith(RESOURCES.schedules, 'team-sre', 'checkout-morning-report', { spec: { suspend: null } });
    await screen.findByRole('button', { name: 'Suspend' });
  });

  it('explains why a schedule is not ready', async () => {
    renderView('/schedules/team-sre/weekly-dependency-review');
    const notice = await screen.findByText('Not ready: Suspended');
    expect(notice.closest('.at-notice')).toHaveTextContent(/no new runs start until it is resumed/);
    expect(explainReady({ type: 'Ready', status: 'False', reason: 'InvalidTimeZone' })).toMatch(/IANA name/);
    expect(explainReady({ type: 'Ready', status: 'False', reason: 'InvalidSchedule' })).toMatch(/cron expression/);
    expect(explainReady({ type: 'Ready', status: 'False', reason: 'AgentNotFound' })).toMatch(/does not exist in this namespace/);
    expect(explainReady({ type: 'Ready', status: 'True' })).toBeUndefined();
  });

  it('creates a schedule with the friendly picker, after showing the agent definition and the YAML', async () => {
    const user = userEvent.setup();
    const { kube, visited } = renderView('/schedules');
    await user.click(await screen.findByRole('button', { name: 'New schedule' }));
    const dialog = await screen.findByRole('dialog', { name: 'New schedule' });
    await user.type(await within(dialog).findByRole('combobox', { name: /Namespace/ }), 'team-sre');
    await user.type(within(dialog).getByRole('textbox', { name: /^Name/ }), 'standup');
    await user.selectOptions(within(dialog).getByRole('combobox', { name: /^Agent/ }), 'sre-agent');
    // The system prompt, the model and the connectors are the agent's own, shown read-only.
    expect(within(dialog).getByText(/You are the SRE on call/)).toBeInTheDocument();
    expect(within(dialog).getByText('anthropic/claude-sonnet-5-5')).toBeInTheDocument();
    await user.type(within(dialog).getByRole('textbox', { name: /^Prompt/ }), 'Summarise yesterday.');

    await user.selectOptions(within(dialog).getByRole('combobox', { name: 'Repeat' }), 'weekly');
    expect(within(dialog).getByRole('checkbox', { name: 'Monday' })).toBeChecked();
    await user.click(within(dialog).getByRole('checkbox', { name: 'Friday' }));
    fireEvent.change(within(dialog).getByLabelText('At'), { target: { value: '07:30' } });
    await user.selectOptions(within(dialog).getByRole('combobox', { name: 'Time zone' }), 'UTC');
    expect(within(dialog).getByText('Every Monday to Thursday at 07:30')).toBeInTheDocument();
    expect(within(dialog).getByText(/Next runs:/)).toBeInTheDocument();

    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText(/kind: AgentSchedule/)).toHaveTextContent(/schedule: "?30 7 \* \* 1-4/);
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(visited).toEqual(['/schedules/team-sre/standup']));
    expect((await kube.get<AgentSchedule>(RESOURCES.schedules, 'team-sre', 'standup')).spec).toEqual({
      agent: 'sre-agent',
      input: 'Summarise yesterday.',
      schedule: '30 7 * * 1-4',
      timeZone: 'UTC',
    });
  });

  it('checks a custom expression and a week without days before anything is reviewed', async () => {
    const user = userEvent.setup();
    renderView('/schedules');
    await user.click(await screen.findByRole('button', { name: 'New schedule' }));
    const dialog = await screen.findByRole('dialog', { name: 'New schedule' });
    await user.type(await within(dialog).findByRole('combobox', { name: /Namespace/ }), 'team-sre');
    await user.type(within(dialog).getByRole('textbox', { name: /^Name/ }), 'bad');
    await user.selectOptions(within(dialog).getByRole('combobox', { name: /^Agent/ }), 'docs-agent');
    await user.type(within(dialog).getByRole('textbox', { name: /^Prompt/ }), 'x');

    await user.selectOptions(within(dialog).getByRole('combobox', { name: 'Repeat' }), 'custom');
    const cron = within(dialog).getByRole('textbox', { name: 'Cron expression' });
    // It starts from the expression the picker had.
    expect(cron).toHaveValue('0 8 * * 1-5');
    await user.clear(cron);
    await user.type(cron, '61 * * * *');
    expect(within(dialog).getByText(/minute must be between 0 and 59/)).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(cron).toHaveAttribute('aria-invalid', 'true');
    expect(within(dialog).queryByText(/kind: AgentSchedule/)).not.toBeInTheDocument();
    await user.clear(cron);
    await user.type(cron, '@every 5m');
    expect(within(dialog).getAllByText(/@every is not supported/).length).toBeGreaterThan(0);

    await user.selectOptions(within(dialog).getByRole('combobox', { name: 'Repeat' }), 'weekly');
    for (const day of ['Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday']) {
      await user.click(within(dialog).getByRole('checkbox', { name: day }));
    }
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText(/a weekly schedule needs at least one day/)).toBeInTheDocument();
  });

  it('shows the schedules of an agent on its page', async () => {
    renderView('/agents/team-sre/sre-agent');
    const section = await screen.findByRole('region', { name: 'Schedules (1)' });
    expect(within(section).getByRole('link', { name: 'checkout-morning-report' })).toBeInTheDocument();
    expect(within(section).getByRole('button', { name: 'New schedule' })).toBeInTheDocument();
  });

  it('reads the system prompt from the agent command', () => {
    expect(systemPrompt(['/agent', '--system-prompt=Be brief.'])).toBe('Be brief.');
    expect(systemPrompt(['/agent', '--system-prompt', 'Be kind.'])).toBe('Be kind.');
    expect(systemPrompt(['/agent'])).toBeUndefined();
    expect(systemPrompt(undefined)).toBeUndefined();
  });
});
