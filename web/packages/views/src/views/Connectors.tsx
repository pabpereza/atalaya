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

import React from 'react';
import { ResourceActions, ResourceDialog } from '../forms/ResourceDialog';
import { FormValue } from '../forms/SchemaForm';
import { useKubeList } from '../kube/hooks';
import { Agent, Connector, RESOURCES, SecretRef } from '../kube/types';
import {
  Badge,
  Button,
  ConditionBadge,
  DataTable,
  EmptyState,
  KubeErrorNotice,
  Link,
  LiveIndicator,
  Loading,
  Page,
  Section,
} from '../ui/components';

function endpoint(connector: Connector): string {
  const { spec } = connector;
  if (spec.type === 'mcp') return spec.mcp?.url ?? '—';
  if (spec.type === 'http') return spec.http?.baseURL ?? '—';
  const hosts = spec.ssh?.hosts ?? [];
  return hosts.length > 0 ? `${spec.ssh?.user ? `${spec.ssh.user}@` : ''}${hosts.join(', ')}` : '—';
}

function secretRef(connector: Connector): SecretRef | undefined {
  const { spec } = connector;
  return spec.mcp?.auth?.secretRef ?? spec.http?.auth?.secretRef ?? spec.ssh?.auth?.secretRef;
}

/** Where the credential is kept. Only the reference exists in the API: the value never reaches the console. */
function Credential(props: { connector: Connector }) {
  const ref = secretRef(props.connector);
  if (!ref) return <span className="at-muted">none</span>;
  return (
    <code title="Reference to the secret; the gateway reads the value, the console and the agent never see it">
      {ref.store ?? 'openbao'}:{ref.path}
      {ref.key ? `#${ref.key}` : ''}
    </code>
  );
}

/** A connector has one block, the one of its type: the others are left out of the form and of the object. */
const connectorHidden = (spec: Record<string, FormValue>) => ['mcp', 'ssh', 'http'].filter(type => type !== spec.type);

const CONNECTOR_OVERRIDES = {
  mcp: { open: true },
  ssh: { open: true },
  http: { open: true },
  'mcp.url': { placeholder: 'https://mcp.example.com/mcp' },
  'http.baseURL': { placeholder: 'https://api.example.com' },
};

const agentPath = (agent: Agent) => `/agents/${agent.metadata.namespace}/${agent.metadata.name}`;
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

export function ConnectorsView() {
  const [creating, setCreating] = React.useState<'connector'>();
  const connectors = useKubeList<Connector>(RESOURCES.connectors);
  const agents = useKubeList<Agent>(RESOURCES.agents);
  const reach = (connector: string) =>
    agents.items.filter(agent => agent.status?.effectivePermissions?.some(p => p.connector === connector));
  return (
    <Page
      title="Connectors"
      description={
        <>
          External services the agents can use through the gateway. Which agents may use which of their tools is set by the
          grants, in <Link to="/policies">Policies</Link>.
        </>
      }
      badge={<LiveIndicator state={connectors.state} />}
    >
      <Section
        title={`Connectors (${connectors.items.length})`}
        flush
        actions={<Button onClick={() => setCreating('connector')}>New connector</Button>}
      >
        {connectors.error && connectors.state === 'error' ? (
          <div style={{ padding: 14 }}>
            <KubeErrorNotice error={connectors.error} action="list connectors" />
          </div>
        ) : connectors.state === 'loading' ? (
          <Loading what="connectors" />
        ) : (
          <DataTable
            caption="Connectors"
            rows={[...connectors.items].sort((a, b) => a.metadata.name.localeCompare(b.metadata.name))}
            rowKey={c => c.metadata.name}
            empty={<EmptyState title="No connectors">A platform administrator defines them.</EmptyState>}
            columns={[
              { header: 'Connector', cell: c => <code>{c.metadata.name}</code> },
              { header: 'Type', cell: c => <Badge>{c.spec.type.toUpperCase()}</Badge> },
              { header: 'Endpoint', cell: endpoint },
              { header: 'Credential', cell: c => <Credential connector={c} /> },
              { header: 'Ready', cell: c => <ConditionBadge conditions={c.status?.conditions} type="Ready" /> },
              {
                header: 'Agents that reach it',
                cell: c => {
                  if (agents.state === 'error') return <span className="at-muted">not visible to your account</span>;
                  const found = reach(c.metadata.name);
                  if (found.length === 0) return <span className="at-muted">none</span>;
                  return <AgentLinks agents={found} />;
                },
              },
              { header: 'Description', cell: c => c.spec.description ?? '—' },
              {
                header: 'Actions',
                cell: c => (
                  <ResourceActions
                    resource={RESOURCES.connectors}
                    object={c}
                    what="the connector"
                    overrides={CONNECTOR_OVERRIDES}
                    hidden={connectorHidden}
                    consequence="Agents lose access to its tools at once, and the grants that name it stop applying."
                  />
                ),
              },
            ]}
          />
        )}
      </Section>

      {creating === 'connector' && (
        <ResourceDialog
          resource={RESOURCES.connectors}
          title="New connector"
          what="the connector"
          overrides={CONNECTOR_OVERRIDES}
          hidden={connectorHidden}
          onClose={() => setCreating(undefined)}
          onDone={() => setCreating(undefined)}
        />
      )}
    </Page>
  );
}
