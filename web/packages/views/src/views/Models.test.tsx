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
import { ModelProvider, RESOURCES } from '../kube/types';
import { createHarness, renderView } from '../test/harness';

describe('Models', () => {
  it('lists the providers with their type, endpoint, models, key reference and the agents that use them', async () => {
    renderView('/models');
    const table = await screen.findByRole('table', { name: 'Model providers' });
    const hosted = within(table).getByRole('link', { name: 'anthropic' }).closest('tr')!;
    expect(within(hosted).getByText('Anthropic')).toBeInTheDocument();
    expect(within(hosted).getByText('Anthropic default endpoint')).toBeInTheDocument();
    expect(within(hosted).getByText('claude-sonnet-5-5')).toBeInTheDocument();
    // Only where the key is kept, never a value.
    expect(within(hosted).getByText('kubernetes:anthropic-api-key#apiKey')).toBeInTheDocument();
    expect(within(hosted).getByRole('link', { name: 'team-sre/sre-agent' })).toBeInTheDocument();
    const local = within(table).getByRole('link', { name: 'local-ollama' }).closest('tr')!;
    expect(within(local).getByText('OpenAI-compatible')).toBeInTheDocument();
    expect(within(local).getByText('no key')).toBeInTheDocument();
    expect(within(local).getByRole('link', { name: 'team-sre/docs-agent' })).toBeInTheDocument();
  });

  it('shows a provider: what the gateway says, its models with prices and the agents that use it', async () => {
    renderView('/models/anthropic');
    expect(await screen.findByText('served by the gateway at /models/anthropic', { selector: 'dd' })).toBeInTheDocument();
    const models = screen.getByRole('table', { name: 'Models' });
    const row = within(models).getByText('claude-sonnet-5-5').closest('tr')!;
    expect(within(row).getByText('14.00 €')).toBeInTheDocument();
    const users = screen.getByRole('table', { name: 'Agents that use the provider' });
    expect(within(users).getByRole('link', { name: 'team-sre/incident-responder' })).toBeInTheDocument();
    expect(within(users).queryByText('team-sre/docs-agent')).not.toBeInTheDocument();
  });

  it('creates a local model server: no key, and a URL it needs', async () => {
    const user = userEvent.setup();
    const { kube, visited } = renderView('/models');
    await user.click(await screen.findByRole('button', { name: 'New model provider' }));
    const dialog = await screen.findByRole('dialog', { name: 'New model provider' });
    await user.type((await within(dialog).findAllByRole('textbox', { name: /^Name/ }))[0], 'vllm');
    expect(within(dialog).getByRole('radio', { name: /Local model server/ })).toBeChecked();
    // A local server has no key, so nothing about a key is asked.
    expect(within(dialog).queryByRole('group', { name: /API key/ })).not.toBeInTheDocument();
    expect(within(dialog).getByText(/needs a Service the gateway can reach/)).toBeInTheDocument();
    await user.type(within(within(dialog).getByRole('group', { name: 'Models 1' })).getByRole('textbox', { name: /^Name/ }), 'qwen3');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByRole('textbox', { name: /^URL/ })).toHaveAccessibleDescription(/Required: the address of the model server/);
    await user.type(within(dialog).getByRole('textbox', { name: /^URL/ }), 'http://vllm.models.svc:8000/v1');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    expect(within(dialog).getByText(/kind: ModelProvider/)).toHaveTextContent('type: openai-compatible');
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(visited).toEqual(['/models/vllm']));
    expect((await kube.get<ModelProvider>(RESOURCES.modelProviders, undefined, 'vllm')).spec).toEqual({
      type: 'openai-compatible',
      url: 'http://vllm.models.svc:8000/v1',
      models: [{ name: 'qwen3' }],
    });
  });

  it('creates a hosted provider with a reference to its key, never the key', async () => {
    const user = userEvent.setup();
    const { kube, visited } = renderView('/models');
    await user.click(await screen.findByRole('button', { name: 'New model provider' }));
    const dialog = await screen.findByRole('dialog', { name: 'New model provider' });
    await user.type((await within(dialog).findAllByRole('textbox', { name: /^Name/ }))[0], 'openai');
    await user.click(within(dialog).getByRole('radio', { name: /Hosted provider/ }));
    await user.selectOptions(within(dialog).getByRole('combobox', { name: /^API/ }), 'openai');
    // How to store the key comes with the form; there is no field that takes it.
    expect(within(dialog).getByText(/kubectl -n atalaya-system create secret generic/)).toBeInTheDocument();
    expect(within(dialog).queryByRole('textbox', { name: /value|password|token|secret key/i })).not.toBeInTheDocument();
    await user.type(within(within(dialog).getByRole('group', { name: 'Models 1' })).getByRole('textbox', { name: /^Name/ }), 'gpt-5');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    // Where the key is kept is required for a hosted provider.
    const path = within(dialog).getByRole('textbox', { name: /^Path/ });
    expect(path).toHaveAccessibleDescription(/where its key is kept/);
    await user.selectOptions(within(dialog).getByRole('combobox', { name: 'Store' }), 'kubernetes');
    await user.type(path, 'openai-api-key');
    await user.type(within(dialog).getByRole('textbox', { name: /^Key/ }), 'apiKey');
    await user.click(within(dialog).getByRole('button', { name: 'Review YAML' }));
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(visited).toEqual(['/models/openai']));
    expect((await kube.get<ModelProvider>(RESOURCES.modelProviders, undefined, 'openai')).spec).toEqual({
      type: 'openai',
      auth: { secretRef: { store: 'kubernetes', path: 'openai-api-key', key: 'apiKey' } },
      models: [{ name: 'gpt-5' }],
    });
  });

  it('edits a hosted provider as hosted, and deletes it after saying who loses their model', async () => {
    const user = userEvent.setup();
    const { kube, visited } = renderView('/models/anthropic');
    await user.click(await screen.findByRole('button', { name: 'Edit provider' }));
    const dialog = await screen.findByRole('dialog', { name: 'Edit model provider anthropic' });
    expect(await within(dialog).findByRole('radio', { name: /Hosted provider/ })).toBeChecked();
    expect(within(dialog).getByRole('textbox', { name: /^Path/ })).toHaveValue('anthropic-api-key');
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));

    await user.click(screen.getByRole('button', { name: 'Delete provider' }));
    const confirm = await screen.findByRole('dialog', { name: 'Delete ModelProvider anthropic?' });
    expect(confirm).toHaveTextContent('2 agents you can see will have no model to call');
    await user.click(within(confirm).getByRole('button', { name: 'Delete anthropic' }));
    await waitFor(() => expect(visited).toEqual(['/models']));
    await expect(kube.get(RESOURCES.modelProviders, undefined, 'anthropic')).rejects.toMatchObject({ status: 404 });
  });

  it('disables what RBAC does not allow, with the reason', async () => {
    const harness = createHarness();
    harness.kube.forbid('create', RESOURCES.modelProviders);
    harness.kube.forbid('patch', RESOURCES.modelProviders);
    renderView('/models', harness);
    const create = await screen.findByRole('button', { name: 'New model provider' });
    await waitFor(() => expect(create).toBeDisabled());
    expect(create).toHaveAttribute('title', 'Your account is not allowed to create model providers');
  });
});
