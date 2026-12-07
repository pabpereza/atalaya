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
import { createUnavailableBffClient } from '../bff/mock';
import { BffForbiddenError } from '../bff/types';
import { createHarness, renderView } from '../test/harness';

describe('Security', () => {
  it('charts the decisions and lists the recent denials', async () => {
    const harness = createHarness();
    const query = vi.spyOn(harness.bff, 'query');
    renderView('/security', harness);
    expect(await screen.findByRole('img', { name: 'Policy decisions over time, by outcome' })).toBeInTheDocument();
    expect(await screen.findByRole('img', { name: 'Denials by agent' })).toBeInTheDocument();
    expect(await screen.findByRole('img', { name: 'Denials by rule' })).toBeInTheDocument();

    const table = await screen.findByRole('table', { name: 'Recent decisions' });
    // The default filter shows denials only.
    expect(within(table).getAllByText('Denied').length).toBeGreaterThan(0);
    expect(within(table).queryByText('Allowed')).not.toBeInTheDocument();
    expect(within(table).getAllByText('builtin/ip-literal').length).toBeGreaterThan(0);

    // Only predefined query names leave the browser, never a query language.
    for (const [id] of query.mock.calls) expect(id).toMatch(/^[a-z.-]+$/);
  });

  it('filters by kind and outcome through the BFF', async () => {
    const user = userEvent.setup();
    const harness = createHarness();
    const decisions = vi.spyOn(harness.bff, 'decisions');
    renderView('/security', harness);
    await screen.findByRole('table', { name: 'Recent decisions' });
    await user.selectOptions(screen.getByRole('combobox', { name: 'Kind' }), 'egress');
    await user.selectOptions(screen.getByRole('combobox', { name: 'Outcome' }), 'allow');
    await waitFor(() => expect(decisions).toHaveBeenLastCalledWith(expect.objectContaining({ kind: 'egress', decision: 'allow' })));
    const table = await screen.findByRole('table', { name: 'Recent decisions' });
    await waitFor(() => expect(within(table).queryByText('Tool call')).not.toBeInTheDocument());
    expect(within(table).getAllByText('docs.nginx.com:443').length).toBeGreaterThan(0);
  });

  it('shows empty states while the BFF does not serve the data', async () => {
    renderView('/security', createHarness({ bff: createUnavailableBffClient() }));
    await waitFor(() => expect(screen.getAllByText(/does not serve this data yet/)).toHaveLength(4));
    expect(screen.getByText('No recent decisions yet')).toBeInTheDocument();
    expect(screen.queryByRole('img')).not.toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  it('explains it when the user may not reach the BFF', async () => {
    const harness = createHarness();
    vi.spyOn(harness.bff, 'query').mockRejectedValue(new BffForbiddenError('forbidden', 403));
    vi.spyOn(harness.bff, 'decisions').mockRejectedValue(new BffForbiddenError('forbidden', 403));
    renderView('/security', harness);
    expect(await screen.findByText('Your account cannot read recent decisions')).toBeInTheDocument();
  });
});
