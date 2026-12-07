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
import { useHost } from '../host';
import { useCanI, useKubeList } from '../kube/hooks';
import { RESOURCES, ToolApproval } from '../kube/types';
import { useNamespace } from '../namespace';
import {
  Badge,
  Button,
  Dialog,
  EmptyState,
  KeyValues,
  KubeErrorNotice,
  Link,
  LiveIndicator,
  Loading,
  Notice,
  Page,
  PhaseBadge,
} from '../ui/components';
import { age, dateTime, duration, prettyJson } from '../ui/format';
import { HoldIcon } from '../ui/icons';

/** The current time, refreshed so that countdowns move. */
function useNow(intervalMs: number): number {
  const [now, setNow] = React.useState(Date.now());
  React.useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), intervalMs);
    return () => clearInterval(timer);
  }, [intervalMs]);
  return now;
}

export function approvalPhase(approval: ToolApproval, now: number): 'Pending' | 'Approved' | 'Rejected' | 'Expired' {
  if (approval.spec.decision) return approval.spec.decision;
  if (approval.status?.phase && approval.status.phase !== 'Pending') return approval.status.phase;
  if (approval.spec.expiresAt && new Date(approval.spec.expiresAt).getTime() <= now) return 'Expired';
  return 'Pending';
}

function DecisionDialog(props: {
  approval: ToolApproval;
  decision: 'Approved' | 'Rejected';
  onClose(): void;
}) {
  const { kube } = useHost();
  const { approval, decision } = props;
  const [comment, setComment] = React.useState('');
  const [busy, setBusy] = React.useState(false);
  const [failure, setFailure] = React.useState<Error>();
  const id = React.useId();
  const verb = decision === 'Approved' ? 'Approve' : 'Reject';

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    setBusy(true);
    setFailure(undefined);
    try {
      // The decision is the object's spec.decision: who may set it is Kubernetes RBAC.
      await kube.patch(RESOURCES.approvals, approval.metadata.namespace, approval.metadata.name, {
        spec: { decision, ...(comment.trim() ? { comment: comment.trim() } : {}) },
      });
      props.onClose();
    } catch (error) {
      setFailure(error as Error);
      setBusy(false);
    }
  };

  return (
    <Dialog
      title={`${verb} ${approval.spec.tool}?`}
      onClose={props.onClose}
      footer={
        <>
          <Button onClick={props.onClose}>Cancel</Button>
          <Button variant={decision === 'Approved' ? 'primary' : 'danger'} type="submit" form={id} disabled={busy}>
            {busy ? 'Sending…' : verb}
          </Button>
        </>
      }
    >
      <form id={id} className="at-form" onSubmit={submit}>
        <p style={{ margin: 0 }}>
          The agent <strong>{approval.spec.agent}</strong> will {decision === 'Approved' ? 'run' : 'be refused'}{' '}
          <code>{approval.spec.tool}</code> on <code>{approval.spec.connector}</code> with exactly these arguments. The
          decision cannot be changed afterwards.
        </p>
        <pre>{prettyJson(approval.spec.arguments) || '(no arguments)'}</pre>
        <div className="at-field">
          <label htmlFor={`${id}-comment`}>Comment (optional)</label>
          <textarea
            id={`${id}-comment`}
            className="at-textarea"
            rows={2}
            value={comment}
            onChange={event => setComment(event.target.value)}
          />
          <div className="at-help">Stored with the decision and visible in the audit trail.</div>
        </div>
        {failure && <KubeErrorNotice error={failure} action={`${verb.toLowerCase()} this call`} />}
      </form>
    </Dialog>
  );
}

/** One tool call waiting for a person, with what will run and the rule that asks. */
export function ApprovalCard(props: {
  approval: ToolApproval;
  now: number;
  showSession?: boolean;
  /** Level of the card's heading: 3 under a section (the conversation), 2 right under the page title. */
  level?: 2 | 3;
}) {
  const Heading = props.level === 2 ? 'h2' : 'h3';
  const { approval, now } = props;
  const namespace = approval.metadata.namespace;
  const canDecide = useCanI('patch', RESOURCES.approvals, namespace);
  const [deciding, setDeciding] = React.useState<'Approved' | 'Rejected'>();
  const phase = approvalPhase(approval, now);
  const expires = approval.spec.expiresAt ? new Date(approval.spec.expiresAt).getTime() - now : undefined;
  const headingId = React.useId();

  return (
    <article className="at-approval" data-phase={phase} aria-labelledby={headingId}>
      {phase === 'Pending' && (
        <div className="at-approval-eyebrow">
          <HoldIcon size={14} /> Held for a person
        </div>
      )}
      <div className="at-approval-head">
        <Heading id={headingId}>{approval.spec.tool}</Heading>
        <span className="at-muted">on</span>
        <Badge>{approval.spec.connector}</Badge>
        <PhaseBadge phase={phase} />
        {phase === 'Pending' && expires !== undefined && (
          <Badge tone={expires < 60_000 ? 'danger' : 'neutral'} title={`Rejected by default at ${dateTime(approval.spec.expiresAt)}`}>
            Expires in {duration(expires)}
          </Badge>
        )}
      </div>
      <KeyValues
        inline={phase !== 'Pending'}
        items={[
          ['Agent', <Link key="a" to={`/agents/${namespace}/${approval.spec.agent}`}>{approval.spec.agent}</Link>],
          ...(props.showSession === false
            ? []
            : ([['Session', <Link key="s" to={`/sessions/${namespace}/${approval.spec.session}`}>{`${namespace}/${approval.spec.session}`}</Link>]] as [string, React.ReactNode][])),
          [
            'Rule',
            approval.spec.rule ? (
              <code title="Grant and rule that require the approval">
                {approval.spec.rule.grant}/{approval.spec.rule.name}
              </code>
            ) : undefined,
          ],
          ['Requested', `${age(approval.metadata.creationTimestamp, now)} ago`],
          ...(approval.spec.comment ? ([['Comment', approval.spec.comment]] as [string, React.ReactNode][]) : []),
          ...(approval.status?.decidedAt ? ([['Decided', dateTime(approval.status.decidedAt)]] as [string, React.ReactNode][]) : []),
        ]}
      />
      {/* What would run is in sight while it can still be decided; afterwards it folds away. */}
      <details className="at-tool-args" open={phase === 'Pending'}>
        <summary>
          <span id={`${headingId}-args`}>Arguments</span>
        </summary>
        {/* Scrollable region: reachable by keyboard. */}
        {/* eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex */}
        <pre tabIndex={0} aria-labelledby={`${headingId}-args`}>
          {prettyJson(approval.spec.arguments) || '(no arguments)'}
        </pre>
      </details>
      {phase === 'Pending' && (
        <div className="at-approval-actions">
          <Button variant="primary" disabled={canDecide === false} onClick={() => setDeciding('Approved')}>
            Approve
          </Button>
          <Button variant="danger" disabled={canDecide === false} onClick={() => setDeciding('Rejected')}>
            Reject
          </Button>
          {canDecide === false && (
            <span className="at-muted" role="note">
              Your account is not allowed to decide approvals in {namespace}: it needs “patch” on toolapprovals.
            </span>
          )}
        </div>
      )}
      {deciding && <DecisionDialog approval={approval} decision={deciding} onClose={() => setDeciding(undefined)} />}
    </article>
  );
}

const oldestFirst = (a: ToolApproval, b: ToolApproval) =>
  (a.metadata.creationTimestamp ?? '').localeCompare(b.metadata.creationTimestamp ?? '');

export function ApprovalsView() {
  const { namespace } = useNamespace();
  const approvals = useKubeList<ToolApproval>(RESOURCES.approvals, namespace || undefined);
  const [showDecided, setShowDecided] = React.useState(false);
  const now = useNow(1000);

  const pending = approvals.items.filter(a => approvalPhase(a, now) === 'Pending').sort(oldestFirst);
  const decided = approvals.items
    .filter(a => approvalPhase(a, now) !== 'Pending')
    .sort(oldestFirst)
    .reverse();

  return (
    <Page
      title="Approvals"
      description="Tool calls that a policy holds until a person decides. The agent waits; nothing runs before the decision."
      badge={<LiveIndicator state={approvals.state} />}
      namespaced
      actions={
        <label className="at-check">
          <input type="checkbox" checked={showDecided} onChange={event => setShowDecided(event.target.checked)} />
          Show decided ({decided.length})
        </label>
      }
    >
      {approvals.error && approvals.state === 'error' ? (
        <KubeErrorNotice error={approvals.error} action={`list approvals in ${namespace || 'all namespaces'}`} />
      ) : approvals.state === 'loading' ? (
        <Loading what="approvals" />
      ) : (
        <>
          {pending.length === 0 ? (
            <Notice tone="success" title="Nothing is waiting for approval">
              New requests appear here as soon as a policy holds a call.
            </Notice>
          ) : (
            <div className="at-stack" role="list" aria-label="Pending approvals" style={{ marginBottom: 16 }}>
              {pending.map(approval => (
                <div role="listitem" key={`${approval.metadata.namespace}/${approval.metadata.name}`}>
                  <ApprovalCard approval={approval} now={now} level={2} />
                </div>
              ))}
            </div>
          )}
          {showDecided &&
            (decided.length === 0 ? (
              <EmptyState title="No decided approvals" />
            ) : (
              <div className="at-stack" role="list" aria-label="Decided approvals">
                {decided.map(approval => (
                  <div role="listitem" key={`${approval.metadata.namespace}/${approval.metadata.name}`}>
                    <ApprovalCard approval={approval} now={now} level={2} />
                  </div>
                ))}
              </div>
            ))}
        </>
      )}
    </Page>
  );
}
