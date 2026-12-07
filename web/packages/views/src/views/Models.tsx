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

// Model providers (ModelProvider, cluster-scoped): where the LLMs the agents use
// are served, reached through the LLM gateway. The API key is only ever a
// reference to where it is kept (secretRef): no field of these forms takes a
// key, and the console never reads one.

import React from 'react';
import { CustomFields, DeleteDialog, FormCustomization, ResourceDialog } from '../forms/ResourceDialog';
import { FieldOverride, FormValue } from '../forms/SchemaForm';
import { useHost } from '../host';
import { useCanI, useKubeList } from '../kube/hooks';
import { Agent, ModelProvider, ModelProviderType, RESOURCES, SecretRef } from '../kube/types';
import {
  Badge,
  Button,
  ConditionBadge,
  Conditions,
  DataTable,
  EmptyState,
  KeyValues,
  KubeErrorNotice,
  Link,
  LiveIndicator,
  Loading,
  Page,
  Section,
} from '../ui/components';
import { age, count, euros } from '../ui/format';
import { Choice } from './Scope';

/** Namespace of the platform, where Secrets of the "kubernetes" store live. */
export const PLATFORM_NAMESPACE = 'atalaya-system';

const TYPE_LABEL: Record<ModelProviderType, string> = {
  'openai-compatible': 'OpenAI-compatible',
  openai: 'OpenAI',
  anthropic: 'Anthropic',
};

const typeLabel = (type: string) => TYPE_LABEL[type as ModelProviderType] ?? type;

export const modelPath = (name: string) => `/models/${name}`;

/** Where the key is kept. Only the reference exists in the API: the value never reaches the console. */
function KeyReference(props: { secretRef: SecretRef | undefined }) {
  const ref = props.secretRef;
  if (!ref) return <span className="at-muted">no key</span>;
  return (
    <code title="Reference to the key; the LLM gateway reads the value, the console and the agents never see it">
      {ref.store ?? 'openbao'}:{ref.path}
      {ref.key ? `#${ref.key}` : ''}
    </code>
  );
}

function Endpoint(props: { provider: ModelProvider }) {
  const { spec } = props.provider;
  if (spec.url) return <code className="at-break">{spec.url}</code>;
  return <span className="at-muted">{typeLabel(spec.type)} default endpoint</span>;
}

/** The agents, anywhere the user can see, whose model comes from the provider. */
const usersOf = (agents: Agent[], provider: string) => agents.filter(agent => agent.spec.model?.provider === provider);

const agentPath = (agent: Agent) => `/agents/${agent.metadata.namespace}/${agent.metadata.name}`;

type Kind = 'local' | 'hosted';

/** A provider with a key, or of a hosted type, is hosted; an OpenAI-compatible one without a key, a local server. */
export const providerKind = (spec: Record<string, FormValue>): Kind =>
  spec.auth || (spec.type && spec.type !== 'openai-compatible') ? 'hosted' : 'local';

const URL_PLACEHOLDER: Record<string, string> = {
  local: 'http://ollama.models.svc.cluster.local:11434/v1',
  'openai-compatible': 'https://api.example.com/v1',
  openai: 'https://api.openai.com/v1 (default)',
  anthropic: 'https://api.anthropic.com (default)',
};

/** A text field of the dialog's own fields, with its label, help and error wired for assistive technology. */
function TextField(props: {
  id: string;
  label: string;
  value: string | undefined;
  onChange(value: string | undefined): void;
  required?: boolean;
  error?: string;
  help?: React.ReactNode;
  placeholder?: string;
}) {
  const helpId = `${props.id}-help`;
  return (
    <div className="at-field">
      <label htmlFor={props.id}>
        {props.label}
        {props.required && (
          <span className="at-required" aria-hidden="true">
            {' '}
            *
          </span>
        )}
      </label>
      <input
        id={props.id}
        className="at-input"
        type="text"
        value={props.value ?? ''}
        placeholder={props.placeholder}
        aria-required={props.required || undefined}
        aria-invalid={props.error ? true : undefined}
        aria-describedby={props.help || props.error ? helpId : undefined}
        onChange={event => props.onChange(event.target.value || undefined)}
      />
      {(props.help || props.error) && (
        <div id={helpId}>
          {props.error && <div className="at-error-text">{props.error}</div>}
          {props.help && <div className="at-help">{props.help}</div>}
        </div>
      )}
    </div>
  );
}

/** How to keep the key where the gateway reads it, without it ever going through the console. */
function KeyHelp(props: { id: string }) {
  return (
    <div className="at-help at-key-help" id={props.id}>
      <p>
        The key is never typed here: the provider only names where it is kept, and the LLM gateway reads it from there.
        Neither the console, nor the manifests, nor the agents&rsquo; sandboxes ever hold it. Store it first:
      </p>
      <ul>
        <li>
          <strong>Kubernetes</strong>: path = name of a Secret in <code>{PLATFORM_NAMESPACE}</code>, key = the entry in it.
          <pre className="at-command">
            kubectl -n {PLATFORM_NAMESPACE} create secret generic &lt;name&gt; --from-literal=apiKey=&lt;your key&gt;
          </pre>
        </li>
        <li>
          <strong>OpenBao</strong> (the default): path = path of the secret, key = its field.
          <pre className="at-command">bao kv put secret/platform/models/&lt;name&gt; apiKey=&lt;your key&gt;</pre>
        </li>
      </ul>
    </div>
  );
}

/**
 * The two common cases, made easy: a model server of one's own (Ollama, vLLM...)
 * that speaks the OpenAI API and needs no key, or a hosted provider whose key the
 * gateway adds. The kind is not a field of the API: it only decides what the
 * form offers. Type, URL and key are rendered here, in that order; the models
 * come from the generated form.
 */
function ProviderFields(props: CustomFields & { kind: Kind; onKind(kind: Kind): void }) {
  const { spec, setSpec, idPrefix, kind, errors } = props;
  const name = `${idPrefix}-kind`;
  const typeId = `${idPrefix}-type`;
  const secretRef = (spec.auth as { secretRef?: Partial<SecretRef> } | undefined)?.secretRef ?? {};
  const setRef = (field: keyof SecretRef, value: string | undefined) =>
    setSpec(current => {
      const ref = { ...((current.auth as { secretRef?: Partial<SecretRef> } | undefined)?.secretRef ?? {}), [field]: value };
      return { ...current, auth: { secretRef: ref } };
    });
  const choose = (next: Kind) => {
    props.onKind(next);
    setSpec(current => {
      if (next === 'local') {
        // A local server speaks the OpenAI API and needs no key: nothing of a key is kept.
        const rest = { ...current };
        delete rest.auth;
        return { ...rest, type: 'openai-compatible' };
      }
      return { ...current, type: current.type && current.type !== 'openai-compatible' ? current.type : 'anthropic' };
    });
  };
  const radio = (value: Kind, title: string, help: string) => (
    <Choice name={name} value={value} checked={kind === value} onChange={() => choose(value)} help={help}>
      <strong>{title}</strong>
    </Choice>
  );
  const hostedType = (spec.type as string) || 'anthropic';
  return (
    <>
      <fieldset className="at-fieldset">
        <legend>What kind of provider?</legend>
        <div className="at-choices">
          {radio('local', 'Local model server', 'Ollama, vLLM… OpenAI-compatible, no key.')}
          {radio('hosted', 'Hosted provider', 'OpenAI, Anthropic, or OpenAI-compatible with a key.')}
        </div>
      </fieldset>
      {kind === 'hosted' && (
        <div className="at-field">
          <label htmlFor={typeId}>
            API
            <span className="at-required" aria-hidden="true">
              {' '}
              *
            </span>
          </label>
          <select
            id={typeId}
            className="at-select"
            value={hostedType}
            aria-required="true"
            aria-invalid={errors.type ? true : undefined}
            aria-describedby={`${typeId}-help`}
            onChange={event => setSpec(current => ({ ...current, type: event.target.value }))}
          >
            <option value="anthropic">Anthropic</option>
            <option value="openai">OpenAI</option>
            <option value="openai-compatible">OpenAI-compatible (with a key)</option>
          </select>
          <div id={`${typeId}-help`}>
            {errors.type && <div className="at-error-text">{errors.type}</div>}
            <div className="at-help">The API the provider speaks. OpenAI and Anthropic need no URL: their endpoint is known.</div>
          </div>
        </div>
      )}
      <TextField
        id={`${idPrefix}-url`}
        label="URL"
        required={kind === 'local' || hostedType === 'openai-compatible'}
        value={spec.url as string | undefined}
        onChange={value => setSpec(current => ({ ...current, url: value }))}
        error={errors.url}
        placeholder={kind === 'local' ? URL_PLACEHOLDER.local : URL_PLACEHOLDER[hostedType]}
        help={
          kind === 'local' ? (
            <>
              Base URL of the server&rsquo;s OpenAI API (<code>…/v1</code>), as the gateway reaches it. A server outside the
              cluster needs a Service the gateway can reach (an <code>ExternalName</code> Service, or a Service with its own
              Endpoints): put that Service&rsquo;s address here.
            </>
          ) : (
            'Base URL of the provider’s API. Leave it empty for OpenAI and Anthropic.'
          )
        }
      />
      {kind === 'hosted' && (
        <fieldset className="at-fieldset" aria-describedby={`${idPrefix}-key-help`}>
          <legend>
            API key: where it is kept
            <span className="at-required" aria-hidden="true">
              {' '}
              *
            </span>
          </legend>
          <KeyHelp id={`${idPrefix}-key-help`} />
          <div className="at-field">
            <label htmlFor={`${idPrefix}-store`}>Store</label>
            <select
              id={`${idPrefix}-store`}
              className="at-select"
              value={secretRef.store ?? ''}
              onChange={event => setRef('store', event.target.value || undefined)}
            >
              <option value="">Default (openbao)</option>
              <option value="openbao">openbao</option>
              <option value="kubernetes">kubernetes</option>
            </select>
          </div>
          <TextField
            id={`${idPrefix}-path`}
            label="Path"
            required
            value={secretRef.path}
            onChange={value => setRef('path', value)}
            error={errors['auth.secretRef.path'] ?? errors['auth.secretRef'] ?? errors.auth}
            placeholder={secretRef.store === 'kubernetes' ? 'anthropic-api-key' : 'platform/models/anthropic'}
            help={
              secretRef.store === 'kubernetes'
                ? `Name of the Secret in ${PLATFORM_NAMESPACE}.`
                : 'Path of the secret in OpenBao.'
            }
          />
          <TextField
            id={`${idPrefix}-key`}
            label="Key"
            value={secretRef.key}
            onChange={value => setRef('key', value)}
            error={errors['auth.secretRef.key']}
            placeholder="apiKey"
            help="Entry inside the secret that holds the key. The gateway's default when empty."
          />
        </fieldset>
      )}
    </>
  );
}

/** Create or change a provider: the choice of the kind of provider, then the models from the generated form. */
export function ModelProviderDialog(props: { existing?: ModelProvider; onClose(): void; onDone(provider: ModelProvider): void }) {
  const [kind, setKind] = React.useState<Kind>(() =>
    props.existing ? providerKind(props.existing.spec as unknown as Record<string, FormValue>) : 'local'
  );
  const overrides: Record<string, FieldOverride> = {
    models: { help: 'The models agents may ask for, by the name the provider knows them. At least one.' },
    'models.name': { placeholder: kind === 'local' ? 'llama3.2' : 'claude-sonnet-5-5' },
    'models.priceEURPerMTokens': { label: 'Price in EUR per million tokens' },
  };
  const customization: FormCustomization = {
    controlled: ['type', 'url', 'auth'],
    custom: fields => <ProviderFields {...fields} kind={kind} onKind={setKind} />,
    check: spec => {
      const errors: Record<string, string> = {};
      if (!spec.url && (kind === 'local' || spec.type === 'openai-compatible')) {
        errors.url = kind === 'local' ? 'Required: the address of the model server' : 'Required for an OpenAI-compatible provider';
      }
      const auth = spec.auth as { secretRef?: SecretRef } | undefined;
      if (kind === 'hosted' && !auth?.secretRef?.path) {
        errors['auth.secretRef.path'] = 'Required for a hosted provider: where its key is kept';
      }
      return errors;
    },
  };
  return (
    <ResourceDialog
      resource={RESOURCES.modelProviders}
      existing={props.existing}
      title={props.existing ? `Edit model provider ${props.existing.metadata.name}` : 'New model provider'}
      what="the model provider"
      initial={{ type: 'openai-compatible', models: [{}] }}
      overrides={overrides}
      {...customization}
      onClose={props.onClose}
      onDone={created => props.onDone(created as ModelProvider)}
    />
  );
}

function AgentLinks(props: { agents: Agent[] }) {
  return (
    <span className="at-chips">
      {props.agents.map(agent => (
        <Link key={agentPath(agent)} to={agentPath(agent)}>
          {agent.metadata.namespace}/{agent.metadata.name}
        </Link>
      ))}
    </span>
  );
}

export function ModelsView() {
  const host = useHost();
  const providers = useKubeList<ModelProvider>(RESOURCES.modelProviders);
  const agents = useKubeList<Agent>(RESOURCES.agents);
  const canCreate = useCanI('create', RESOURCES.modelProviders);
  const [creating, setCreating] = React.useState(false);

  return (
    <Page
      title="Models"
      description="Where the models the agents use are served. Agents reach them only through the LLM gateway, which adds the key and counts the tokens."
      badge={<LiveIndicator state={providers.state} />}
      actions={
        <Button
          variant="primary"
          disabled={canCreate === false}
          title={canCreate === false ? 'Your account is not allowed to create model providers' : undefined}
          onClick={() => setCreating(true)}
        >
          New model provider
        </Button>
      }
    >
      {providers.error && providers.state === 'error' ? (
        <KubeErrorNotice error={providers.error} action="list model providers" />
      ) : (
        <Section title={count(providers.items.length, 'model provider')} flush>
          {providers.state === 'loading' ? (
            <Loading what="model providers" />
          ) : (
            <DataTable
              caption="Model providers"
              rows={[...providers.items].sort((a, b) => a.metadata.name.localeCompare(b.metadata.name))}
              rowKey={p => p.metadata.name}
              empty={
                <EmptyState title="No model providers">
                  Without one, agents have no model to call. Add a local model server or a hosted provider.
                </EmptyState>
              }
              columns={[
                { header: 'Provider', cell: p => <Link to={modelPath(p.metadata.name)}>{p.metadata.name}</Link> },
                { header: 'Type', cell: p => <Badge>{typeLabel(p.spec.type)}</Badge> },
                { header: 'Endpoint', cell: p => <Endpoint provider={p} /> },
                {
                  header: 'Models',
                  cell: p => (
                    <span className="at-chips">
                      {(p.spec.models ?? []).map(model => (
                        <span className="at-chip" key={model.name}>
                          {model.name}
                        </span>
                      ))}
                    </span>
                  ),
                },
                { header: 'Key', cell: p => <KeyReference secretRef={p.spec.auth?.secretRef} /> },
                { header: 'Ready', cell: p => <ConditionBadge conditions={p.status?.conditions} type="Ready" /> },
                {
                  header: 'Used by',
                  cell: p => {
                    if (agents.state === 'error') return <span className="at-muted">not visible to your account</span>;
                    const found = usersOf(agents.items, p.metadata.name);
                    return found.length === 0 ? <span className="at-muted">no agent</span> : <AgentLinks agents={found} />;
                  },
                },
                { header: 'Age', numeric: true, cell: p => age(p.metadata.creationTimestamp) },
              ]}
            />
          )}
        </Section>
      )}
      {creating && (
        <ModelProviderDialog onClose={() => setCreating(false)} onDone={created => host.navigate(modelPath(created.metadata.name))} />
      )}
    </Page>
  );
}

export function ModelDetailView(props: { name: string }) {
  const { name } = props;
  const host = useHost();
  const providers = useKubeList<ModelProvider>(RESOURCES.modelProviders);
  const agents = useKubeList<Agent>(RESOURCES.agents);
  const canEdit = useCanI('patch', RESOURCES.modelProviders);
  const canDelete = useCanI('delete', RESOURCES.modelProviders);
  const [open, setOpen] = React.useState<'edit' | 'delete'>();
  const provider = providers.items.find(p => p.metadata.name === name);
  const breadcrumb = <Link to="/models">Models</Link>;

  if (providers.error && providers.state === 'error') {
    return (
      <Page title={name} breadcrumb={breadcrumb}>
        <KubeErrorNotice error={providers.error} action="read model providers" />
      </Page>
    );
  }
  if (!provider) {
    return (
      <Page title={name} breadcrumb={breadcrumb}>
        {providers.state === 'loading' ? (
          <Loading what="the model provider" />
        ) : (
          <EmptyState title="Model provider not found">There is no model provider “{name}”.</EmptyState>
        )}
      </Page>
    );
  }

  const users = usersOf(agents.items, name);
  const offered = new Set((provider.spec.models ?? []).map(model => model.name));
  const ready = provider.status?.conditions?.find(c => c.type === 'Ready');

  return (
    <Page
      title={name}
      breadcrumb={breadcrumb}
      badge={<LiveIndicator state={providers.state} />}
      actions={
        <>
          <Button
            disabled={canEdit === false}
            title={canEdit === false ? 'Your account is not allowed to change model providers' : undefined}
            onClick={() => setOpen('edit')}
          >
            Edit provider
          </Button>
          <Button
            variant="danger"
            disabled={canDelete === false}
            title={canDelete === false ? 'Your account is not allowed to delete model providers' : undefined}
            onClick={() => setOpen('delete')}
          >
            Delete provider
          </Button>
        </>
      }
    >
      <div className="at-grid">
        <Section title="Definition">
          <KeyValues
            items={[
              ['Type', typeLabel(provider.spec.type)],
              ['Endpoint', <Endpoint key="e" provider={provider} />],
              ['Key', <KeyReference key="k" secretRef={provider.spec.auth?.secretRef} />],
              ['Ready', <ConditionBadge key="r" conditions={provider.status?.conditions} type="Ready" />],
              ['Gateway', ready?.status === 'True' ? ready.message : undefined],
              ['Created', `${age(provider.metadata.creationTimestamp)} ago`],
            ]}
          />
        </Section>
        <Section title="Conditions" flush>
          <Conditions conditions={provider.status?.conditions} />
        </Section>
      </div>

      <Section title={`Models (${offered.size})`} flush>
        <DataTable
          caption="Models"
          rows={provider.spec.models ?? []}
          rowKey={m => m.name}
          empty={<EmptyState title="No models">A provider needs at least one model.</EmptyState>}
          columns={[
            { header: 'Model', cell: m => <code>{m.name}</code> },
            { header: 'Input (per million tokens)', numeric: true, cell: m => (m.priceEURPerMTokens ? euros(m.priceEURPerMTokens.input) : 'free') },
            { header: 'Output (per million tokens)', numeric: true, cell: m => (m.priceEURPerMTokens ? euros(m.priceEURPerMTokens.output) : 'free') },
            { header: 'Agents', numeric: true, cell: m => users.filter(agent => agent.spec.model?.name === m.name).length },
          ]}
        />
      </Section>

      <Section title={`Agents that use it (${users.length})`} flush>
        {agents.error && agents.state === 'error' ? (
          <div style={{ padding: 14 }}>
            <KubeErrorNotice error={agents.error} action="list agents" />
          </div>
        ) : (
          <DataTable
            caption="Agents that use the provider"
            rows={[...users].sort((a, b) => agentPath(a).localeCompare(agentPath(b)))}
            rowKey={agentPath}
            empty={<EmptyState title="No agent uses this provider">Agents choose it in their model.</EmptyState>}
            columns={[
              {
                header: 'Agent',
                cell: a => (
                  <Link to={agentPath(a)}>
                    {a.metadata.namespace}/{a.metadata.name}
                  </Link>
                ),
              },
              {
                header: 'Model',
                cell: a =>
                  offered.has(a.spec.model?.name ?? '') ? (
                    <code>{a.spec.model?.name}</code>
                  ) : (
                    <Badge tone="warning" title="The provider does not list this model: the gateway will refuse its calls">
                      {a.spec.model?.name} · not offered
                    </Badge>
                  ),
              },
              { header: 'Ready', cell: a => <ConditionBadge conditions={a.status?.conditions} type="Ready" /> },
            ]}
          />
        )}
      </Section>

      {open === 'edit' && (
        <ModelProviderDialog existing={provider} onClose={() => setOpen(undefined)} onDone={() => setOpen(undefined)} />
      )}
      {open === 'delete' && (
        <DeleteDialog
          resource={RESOURCES.modelProviders}
          object={provider}
          consequence={
            users.length === 0
              ? 'The gateway stops serving its models. No agent you can see uses it.'
              : `The gateway stops serving its models, and ${count(users.length, 'agent')} you can see will have no model to call.`
          }
          onClose={() => setOpen(undefined)}
          onDeleted={() => host.navigate('/models')}
        />
      )}
    </Page>
  );
}
