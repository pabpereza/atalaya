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
import { BffForbiddenError, BffUnavailableError, ConversationEvent } from '../bff/types';
import { useHost } from '../host';
import { DeleteDialog } from '../forms/ResourceDialog';
import { useCanI, useKubeList } from '../kube/hooks';
import { AgentSession, KubeError, RESOURCES, ToolApproval } from '../kube/types';
import {
  Badge,
  Button,
  Conditions,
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
  phaseLabel,
  Section,
  Tone,
} from '../ui/components';
import { clock, dateTime, duration, elapsed, prettyJson } from '../ui/format';
import { AgentIcon, ArrowDownIcon, HoldIcon, PersonIcon, ToolIcon } from '../ui/icons';
import { ApprovalCard, approvalPhase } from './Approvals';

const ENDED = ['Completed', 'Failed', 'Cancelled'];

const STREAM_RETRY_MS = 3000;

type ConversationState = 'loading' | 'live' | 'unavailable' | 'forbidden' | 'error';

/** Conversation of a session from the BFF: what happened so far, then new events as they arrive. */
function useConversation(namespace: string, session: string) {
  const { bff } = useHost();
  const [events, setEvents] = React.useState<ConversationEvent[]>([]);
  const [state, setState] = React.useState<ConversationState>('loading');
  const [error, setError] = React.useState<Error>();

  React.useEffect(() => {
    let stopped = false;
    let close: (() => void) | undefined;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let last: string | undefined;
    const fail = (failure: Error) => {
      if (stopped) return;
      setError(failure);
      setState(
        failure instanceof BffUnavailableError ? 'unavailable' : failure instanceof BffForbiddenError ? 'forbidden' : 'error'
      );
    };
    const add = (incoming: ConversationEvent[]) => {
      if (incoming.length === 0) return;
      last = incoming[incoming.length - 1].id;
      setEvents(previous => {
        const known = new Set(previous.map(event => event.id));
        const fresh = incoming.filter(event => !known.has(event.id));
        return fresh.length > 0 ? [...previous, ...fresh] : previous;
      });
    };
    const follow = () => {
      if (stopped) return;
      close = bff.streamConversation(namespace, session, last, {
        onEvent: event => !stopped && add([event]),
        // History stays on screen if the stream drops (the API server and proxies close long requests);
        // it is opened again after the last event seen, so nothing is lost or repeated.
        onError: failure => {
          if (stopped || failure instanceof BffForbiddenError) return;
          timer = setTimeout(follow, STREAM_RETRY_MS);
        },
      });
    };
    setState('loading');
    setEvents([]);
    bff.conversation(namespace, session).then(initial => {
      if (stopped) return;
      add(initial);
      setState('live');
      follow();
    }, fail);
    return () => {
      stopped = true;
      close?.();
      if (timer) clearTimeout(timer);
    };
  }, [bff, namespace, session]);

  return { events, state, error };
}

const TOOL_STATUS: Record<string, { label: string; tone: Tone }> = {
  started: { label: 'Running', tone: 'info' },
  succeeded: { label: 'Succeeded', tone: 'success' },
  failed: { label: 'Failed', tone: 'danger' },
  denied: { label: 'Denied by policy', tone: 'danger' },
  'awaiting-approval': { label: 'Waiting for approval', tone: 'warning' },
};

type ToolEventData = Extract<ConversationEvent, { type: 'tool' }>;

/** One tool call, from the request to its end: the events the backend sends for it, folded together. */
interface ToolCall {
  type: 'call';
  id: string;
  /** When the call was asked for, and when its last event came. */
  time: string;
  lastTime: string;
  connector: string;
  tool: string;
  arguments?: string;
  status: ToolEventData['status'];
  /** The call was held for a person at some point. */
  held: boolean;
  approval?: string;
  durationMs?: number;
  policyId?: string;
  message?: string;
}

type Entry = Exclude<ConversationEvent, { type: 'tool' }> | ToolCall;

const OPEN: ToolEventData['status'][] = ['started', 'awaiting-approval'];

/**
 * The conversation with each tool call as one entry. The backend tells a call in steps (started,
 * waiting for approval, succeeded...) that carry no identifier of the call: a step belongs to the
 * latest call of the same tool with the same arguments that has not ended yet.
 */
export function foldToolCalls(events: ConversationEvent[]): Entry[] {
  const entries: Entry[] = [];
  const calls: ToolCall[] = [];
  for (const event of events) {
    if (event.type !== 'tool') {
      entries.push(event);
      continue;
    }
    const same = (call: ToolCall) =>
      call.connector === event.connector && call.tool === event.tool && call.arguments === event.arguments && OPEN.includes(call.status);
    let call = [...calls].reverse().find(same);
    if (!call) {
      call = { type: 'call', id: event.id, time: event.time, lastTime: event.time, connector: event.connector, tool: event.tool, arguments: event.arguments, status: event.status, held: false };
      calls.push(call);
      entries.push(call);
    }
    call.status = event.status;
    call.lastTime = event.time;
    call.held ||= event.status === 'awaiting-approval';
    call.approval ??= event.approval;
    call.policyId = event.policyId ?? call.policyId;
    call.durationMs = event.durationMs ?? call.durationMs;
    call.message = event.message ?? call.message;
  }
  return entries;
}

/** The arguments of a call on one line: `service: web · environment: production`. */
function argumentsPreview(text: string | undefined): string {
  if (!text) return '';
  try {
    const value: unknown = JSON.parse(text);
    if (value && typeof value === 'object' && !Array.isArray(value)) {
      return Object.entries(value)
        .map(([key, item]) => `${key}: ${typeof item === 'string' ? item : JSON.stringify(item)}`)
        .join(' · ');
    }
  } catch {
    // Not JSON: shown as it came.
  }
  return text;
}

/** A tool call as a card: what was called, with what, what the policy decided and how long it took. */
function ToolCard(props: { call: ToolCall }) {
  const { call } = props;
  const status = TOOL_STATUS[call.status] ?? { label: call.status, tone: 'neutral' as Tone };
  const preview = argumentsPreview(call.arguments);
  return (
    <div className="at-tool-event" data-status={call.status}>
      <div className="at-tool-head">
        <span className="at-tool-icon">
          <ToolIcon />
        </span>
        <span className="at-tool-title">
          <code>{call.tool}</code>
        </span>
        <span className="at-muted">
          on <code>{call.connector}</code>
        </span>
        <Badge tone={status.tone} dot active={call.status === 'started' ? 'running' : call.status === 'awaiting-approval' ? 'waiting' : undefined}>
          {status.label}
        </Badge>
        {call.held && call.status !== 'awaiting-approval' && <span className="at-muted">after an approval</span>}
        <span className="at-tool-meta">
          {call.durationMs !== undefined && <span title="How long the call took, the wait for an approval included">{elapsed(call.durationMs)}</span>}
          {call.policyId && (
            <span>
              rule <code>{call.policyId}</code>
            </span>
          )}
          <span>{clock(call.time)}</span>
        </span>
      </div>
      {call.message && <div>{call.message}</div>}
      {call.arguments && (
        <details className="at-tool-args">
          <summary>
            <span>Arguments</span>
            <span className="at-tool-preview">{preview}</span>
          </summary>
          <pre>{prettyJson(call.arguments)}</pre>
        </details>
      )}
    </div>
  );
}

/** JSON an agent or a person wrote as a message: the whole text, or what follows a label ("results: [...]"). */
function structuredContent(text: string): { label?: string; value: object } | undefined {
  const parse = (candidate: string): object | undefined => {
    if (!/^[[{]/.test(candidate)) return undefined;
    try {
      const value: unknown = JSON.parse(candidate);
      return value && typeof value === 'object' ? value : undefined;
    } catch {
      return undefined;
    }
  };
  const trimmed = text.trim();
  const labelled = trimmed.match(/^([^\n{[]{1,60}?):\s*([[{][\s\S]*)$/);
  let found = labelled ? parse(labelled[2]) : parse(trimmed);
  if (!found) return undefined;
  let label = labelled?.[1].trim();
  // {"steps": [...]}: the list is the content, and its key the label.
  const keys = Array.isArray(found) ? [] : Object.keys(found);
  if (!label && keys.length === 1 && Array.isArray((found as Record<string, unknown>)[keys[0]])) {
    label = keys[0];
    found = (found as Record<string, unknown[]>)[keys[0]];
  }
  return { label, value: found };
}

const isRecord = (value: unknown): value is Record<string, unknown> => !!value && typeof value === 'object' && !Array.isArray(value);

const pairText = (value: unknown) => (typeof value === 'string' ? value : JSON.stringify(value));

// A yes or no is colored only where the name of the field says which of the two is the good one.
const GOOD = /^(ok|success|succeeded|passed|allowed)$/i;
const BAD = /^(denied|failed|error|blocked)$/i;

function Pair(props: { name: string; value: unknown }) {
  const text = pairText(props.value);
  const good = GOOD.test(props.name) ? props.value === true : BAD.test(props.name) ? props.value === false : undefined;
  const tone = typeof props.value !== 'boolean' || good === undefined ? undefined : good ? 'success' : 'danger';
  return (
    <span className="at-pair" data-tone={tone} title={text.slice(0, 600)}>
      <span>{props.name}</span>
      <span>{text.slice(0, 160)}</span>
    </span>
  );
}

/** A list of objects as rows of `name value` pairs; anything else as indented JSON. Folded when it is long. */
function StructuredBlock(props: { label?: string; value: object }) {
  const { value } = props;
  const rows = Array.isArray(value) && value.length > 0 && value.every(isRecord) ? (value as Record<string, unknown>[]) : undefined;
  const size = Array.isArray(value) ? `${value.length} item${value.length === 1 ? '' : 's'}` : `${Object.keys(value).length} field${Object.keys(value).length === 1 ? '' : 's'}`;
  const pretty = JSON.stringify(value, null, 2);
  return (
    <details className="at-struct" open={rows ? rows.length <= 8 : pretty.length <= 400}>
      <summary>
        {props.label ?? 'Structured content'}
        <span className="at-struct-count">{size}</span>
      </summary>
      {rows ? (
        <ol className="at-struct-rows">
          {rows.map((row, index) => {
            // {"tool": {...}}: the only key names the row, and its fields are the pairs.
            const keys = Object.keys(row);
            const inner = keys.length === 1 && isRecord(row[keys[0]]) ? (row[keys[0]] as Record<string, unknown>) : undefined;
            return (
              <li key={index}>
                {inner && <strong className="at-id">{keys[0]}</strong>}
                {Object.entries(inner ?? row).map(([name, item]) => (
                  <Pair key={name} name={name} value={item} />
                ))}
              </li>
            );
          })}
        </ol>
      ) : (
        // Scrollable region: reachable by keyboard.
        // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
        <pre tabIndex={0}>{pretty}</pre>
      )}
    </details>
  );
}

/** One side's turn in the conversation: who, when, and what was said, as text or as a structured block. */
function Message(props: { from: 'user' | 'agent'; author: string; time: string | undefined; text: string }) {
  const content = structuredContent(props.text);
  return (
    <div className="at-message" data-role={props.from}>
      <span className="at-avatar" aria-hidden="true">
        {props.from === 'user' ? <PersonIcon /> : <AgentIcon />}
      </span>
      <div className="at-message-meta">
        <span className="at-message-author">{props.author}</span>
        <span>{clock(props.time)}</span>
      </div>
      <div className="at-bubble" data-structured={content ? '' : undefined}>
        {content ? <StructuredBlock label={content.label} value={content.value} /> : props.text}
      </div>
    </div>
  );
}

/**
 * Cancelling ends the session and keeps it, with its history: the console asks
 * the backend, which also tells the agent to stop, and when the backend is not
 * there it asks Kubernetes directly (`spec.cancelRequested`). Deleting is a
 * different action, with its own button and its own confirmation.
 */
function CancelDialog(props: { session: AgentSession; onClose(): void }) {
  const host = useHost();
  const namespace = props.session.metadata.namespace!;
  const name = props.session.metadata.name;
  const [busy, setBusy] = React.useState(false);
  const [failure, setFailure] = React.useState<Error>();

  const cancel = async () => {
    setBusy(true);
    setFailure(undefined);
    try {
      try {
        await host.bff.cancelSession(namespace, name);
      } catch (error) {
        if (!(error instanceof BffUnavailableError)) throw error;
        // Without the backend the cancellation is declared on the object; the operator carries it out.
        await host.kube.patch(RESOURCES.sessions, namespace, name, { spec: { cancelRequested: true } });
      }
      props.onClose();
    } catch (error) {
      setFailure(error as Error);
      setBusy(false);
    }
  };

  return (
    <Dialog
      title={`Cancel session ${name}?`}
      onClose={props.onClose}
      footer={
        <>
          <Button onClick={props.onClose}>Keep it running</Button>
          <Button variant="danger" disabled={busy} onClick={cancel}>
            {busy ? 'Cancelling…' : 'Cancel session'}
          </Button>
        </>
      }
    >
      <p style={{ margin: 0 }}>
        The agent is told to stop, the session ends as “Cancelled” and its sandbox is released. Calls waiting for
        approval are dropped. The session and its conversation stay; a cancelled session cannot be resumed.
      </p>
      {failure &&
        (failure instanceof BffForbiddenError ? (
          <Notice tone="danger" title="Your account is not allowed to cancel this session">
            Cancelling needs “update” on agentsessions in {namespace}, which Kubernetes RBAC has not granted you. Server
            message: {failure.message}
          </Notice>
        ) : failure instanceof KubeError ? (
          <KubeErrorNotice error={failure} action="cancel the session" />
        ) : (
          <Notice tone="danger" title="Could not cancel the session">
            {failure.message}
          </Notice>
        ))}
    </Dialog>
  );
}

function Composer(props: { session: AgentSession; conversation: ConversationState; allowed: boolean | undefined; busyAgent: boolean }) {
  const { bff } = useHost();
  const [text, setText] = React.useState('');
  const [busy, setBusy] = React.useState(false);
  const [failure, setFailure] = React.useState<string>();
  const id = React.useId();
  const phase = props.session.status?.phase ?? 'Pending';

  let blocked: string | undefined;
  if (ENDED.includes(phase)) blocked = `The session is ${phase.toLowerCase()}: it no longer accepts messages.`;
  else if (props.allowed === false) {
    blocked = `Your account is not allowed to talk to this session: it needs “update” on agentsessions in ${props.session.metadata.namespace}.`;
  } else if (props.conversation === 'unavailable') blocked = 'The console backend cannot be reached: messages cannot be sent.';
  else if (props.conversation === 'forbidden') blocked = 'Your account is not allowed to talk to this session.';
  else if (phase === 'Pending') blocked = 'The session has no sandbox yet: it takes messages once it is working.';
  else if (phase === 'AwaitingApproval') blocked = 'The agent is waiting for an approval: decide it above to continue.';
  else if (phase === 'Paused') blocked = 'The session is paused: it cannot act until its budget allows it again.';
  const hint = props.busyAgent
    ? 'The agent is working on your message; it takes the next one when it asks. Ctrl+Enter sends.'
    : 'Ctrl+Enter sends the message.';

  const send = async (event: React.FormEvent) => {
    event.preventDefault();
    const message = text.trim();
    if (!message) return;
    setBusy(true);
    setFailure(undefined);
    try {
      await bff.sendMessage(props.session.metadata.namespace!, props.session.metadata.name, message);
      setText('');
    } catch (error) {
      setFailure((error as Error).message);
    } finally {
      setBusy(false);
    }
  };

  return (
    <form className="at-composer" onSubmit={send}>
      <label htmlFor={id} className="at-sr-only">
        Message to the agent
      </label>
      <div className="at-composer-row">
        <textarea
          id={id}
          className="at-textarea"
          rows={2}
          value={text}
          disabled={!!blocked}
          placeholder={phase === 'AwaitingInput' ? 'The agent is waiting for your answer' : 'Message to the agent'}
          aria-describedby={`${id}-note`}
          onChange={event => setText(event.target.value)}
          onKeyDown={event => {
            if (event.key === 'Enter' && (event.metaKey || event.ctrlKey)) void send(event);
          }}
        />
        <Button variant="primary" type="submit" disabled={!!blocked || busy || !text.trim()}>
          {busy ? 'Sending…' : 'Send'}
        </Button>
      </div>
      <div id={`${id}-note`} className={failure ? 'at-error-text' : 'at-help'} role={failure ? 'alert' : undefined}>
        {failure ? `The message was not sent: ${failure}` : blocked ?? hint}
      </div>
    </form>
  );
}

interface TimelineEntry {
  time: string;
  label: React.ReactNode;
  /** Color of the entry's node on the rail: what kind of thing happened, and how it went. */
  tone?: Tone;
}

const PHASE_NODE: Record<string, Tone> = {
  Working: 'info',
  AwaitingInput: 'warning',
  AwaitingApproval: 'warning',
  Paused: 'warning',
  Completed: 'success',
  Failed: 'danger',
};

function timeline(session: AgentSession, approvals: ToolApproval[], events: ConversationEvent[]): TimelineEntry[] {
  // What the conversation tells, in the order it happened.
  const told: TimelineEntry[] = [];
  const asked = new Set<string>();
  for (const event of events) {
    if (event.type === 'status') told.push({ time: event.time, label: <>Phase: {phaseLabel(event.phase)}</>, tone: PHASE_NODE[event.phase] });
    if (event.type === 'tool') {
      if (event.status === 'awaiting-approval' && event.approval) asked.add(event.approval);
      told.push({
        time: event.time,
        tone: TOOL_STATUS[event.status]?.tone,
        label: (
          <>
            <code>{event.tool}</code> {TOOL_STATUS[event.status]?.label.toLowerCase() ?? event.status}
          </>
        ),
      });
    }
  }
  // What only Kubernetes tells, by time.
  const known: TimelineEntry[] = [];
  const add = (time: string | undefined, label: React.ReactNode, tone?: Tone) => time && known.push({ time, label, tone });
  add(session.status?.startedAt, 'Sandbox ready, agent started', 'info');
  for (const approval of approvals) {
    if (!asked.has(approval.metadata.name)) {
      add(
        approval.metadata.creationTimestamp,
        <>
          Approval requested for <code>{approval.spec.tool}</code>
        </>,
        'warning'
      );
    }
    add(
      approval.status?.decidedAt,
      <>
        <code>{approval.spec.tool}</code> {approval.spec.decision?.toLowerCase() ?? 'decided'}
      </>,
      approval.spec.decision === 'Approved' ? 'success' : approval.spec.decision === 'Rejected' ? 'danger' : undefined
    );
  }
  add(session.status?.completedAt, `Session ended (${session.status?.phase ?? 'ended'})`, PHASE_NODE[session.status?.phase ?? '']);
  known.sort((a, b) => new Date(a.time).getTime() - new Date(b.time).getTime());

  // Kubernetes times have whole seconds and the conversation's have fractions, so the two cannot be
  // ordered within a second: the conversation keeps its own order, and each Kubernetes entry goes
  // after everything told in its second.
  const entries: TimelineEntry[] = [];
  if (session.metadata.creationTimestamp) entries.push({ time: session.metadata.creationTimestamp, label: 'Session created' });
  const second = (time: string) => Math.floor(new Date(time).getTime() / 1000);
  let next = 0;
  for (const entry of told) {
    while (next < known.length && second(known[next].time) < second(entry.time)) entries.push(known[next++]);
    entries.push(entry);
  }
  return [...entries, ...known.slice(next)];
}

export function SessionDetailView(props: { namespace: string; name: string }) {
  const { namespace, name } = props;
  const sessions = useKubeList<AgentSession>(RESOURCES.sessions, namespace);
  const approvals = useKubeList<ToolApproval>(RESOURCES.approvals, namespace);
  const conversation = useConversation(namespace, name);
  const canUpdate = useCanI('update', RESOURCES.sessions, namespace);
  const canDelete = useCanI('delete', RESOURCES.sessions, namespace);
  const host = useHost();
  const [cancelling, setCancelling] = React.useState(false);
  const [deleting, setDeleting] = React.useState(false);
  const [now, setNow] = React.useState(Date.now());
  const scroller = React.useRef<HTMLDivElement>(null);
  const layout = React.useRef<HTMLDivElement>(null);

  React.useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 5000);
    return () => clearInterval(timer);
  }, []);

  const session = sessions.items.find(s => s.metadata.name === name);
  const own = approvals.items.filter(a => a.spec.session === name);
  const byName = new Map(own.map(a => [a.metadata.name, a]));
  const inline = new Set(
    conversation.events.flatMap(e => (e.type === 'tool' && e.approval && byName.has(e.approval) ? [e.approval] : []))
  );
  // Approvals the conversation does not mention (or all of them while the BFF serves no conversation).
  const loose = own.filter(a => !inline.has(a.metadata.name) && approvalPhase(a, now) === 'Pending');

  // What the operator says is pending (status.pendingApprovals) is shown when the approvals themselves
  // cannot be read: the user still sees what the session waits for, without the buttons.
  const mirrored = (session?.status?.pendingApprovals ?? []).filter(p => !byName.has(p.name));

  const count = conversation.events.length + loose.length;
  React.useEffect(() => {
    const element = scroller.current;
    if (element) element.scrollTop = element.scrollHeight;
  }, [count]);

  const breadcrumb = (
    <>
      <Link to="/sessions">Sessions</Link> / {namespace}
    </>
  );

  if (sessions.error && sessions.state === 'error') {
    return (
      <Page title={name} breadcrumb={breadcrumb}>
        <KubeErrorNotice error={sessions.error} action={`read sessions in ${namespace}`} />
      </Page>
    );
  }
  if (!session) {
    return (
      <Page title={name} breadcrumb={breadcrumb}>
        {sessions.state === 'loading' ? (
          <Loading what="the session" />
        ) : (
          <EmptyState title="Session not found">
            There is no session “{name}” in {namespace}. It may have been deleted.
          </EmptyState>
        )}
      </Page>
    );
  }

  const phase = session.status?.phase ?? 'Pending';
  const ended = ENDED.includes(phase);
  const waiting = own.filter(a => approvalPhase(a, now) === 'Pending');
  /** Brings what the banner talks about into view, and the focus to the first thing to operate in it. */
  const reveal = (selector: string) => {
    const target = layout.current?.querySelector<HTMLElement>(selector);
    target?.scrollIntoView({ block: 'center' });
    target?.querySelector<HTMLElement>('button:not([disabled]), textarea:not([disabled])')?.focus({ preventScroll: true });
  };
  const cancelRequested = session.spec.cancelRequested === true;
  const busyAgent = phase === 'Working' && conversation.events.some(e => e.type === 'message' && e.role === 'user');
  const noHistory = conversation.state === 'unavailable' || conversation.state === 'forbidden';

  return (
    <Page
      title={name}
      breadcrumb={breadcrumb}
      badge={
        <>
          <PhaseBadge phase={phase} />
          <LiveIndicator state={sessions.state} />
        </>
      }
      actions={
        <>
          <Button
            variant="danger"
            disabled={ended || cancelRequested || canUpdate === false}
            title={
              canUpdate === false
                ? `Your account is not allowed to cancel sessions in ${namespace}: it needs “update” on agentsessions`
                : ended
                ? `The session is already ${phase.toLowerCase()}`
                : undefined
            }
            onClick={() => setCancelling(true)}
          >
            {cancelRequested && !ended ? 'Cancelling…' : 'Cancel session'}
          </Button>
          <Button
            disabled={canDelete === false}
            title={
              canDelete === false
                ? `Your account is not allowed to delete sessions in ${namespace}`
                : 'Removes the session and its history from the cluster'
            }
            onClick={() => setDeleting(true)}
          >
            Delete session
          </Button>
        </>
      }
    >
      {waiting.length > 0 ? (
        <div className="at-banner" role="status">
          <span className="at-banner-icon">
            <HoldIcon size={22} />
          </span>
          <div className="at-banner-text">
            <strong>{waiting.length === 1 ? 'A tool call is held until you decide' : `${waiting.length} tool calls are held until you decide`}</strong>
            <span>
              {waiting.map(a => `${a.spec.tool} on ${a.spec.connector}`).join(', ')}. The agent waits; nothing runs before the decision.
            </span>
          </div>
          <Button onClick={() => reveal('.at-approval[data-phase="Pending"]')}>
            <ArrowDownIcon /> Review the call
          </Button>
        </div>
      ) : (
        phase === 'AwaitingInput' && (
          <div className="at-banner" role="status">
            <span className="at-banner-icon">
              <HoldIcon size={22} />
            </span>
            <div className="at-banner-text">
              <strong>The agent asked a question</strong>
              <span>It goes on when it gets an answer in the conversation.</span>
            </div>
            <Button onClick={() => reveal('.at-composer')}>
              <ArrowDownIcon /> Write the answer
            </Button>
          </div>
        )
      )}
      <div className="at-session" ref={layout}>
        <Section title="Conversation" flush>
          {/* Scrollable log: reachable by keyboard; new entries are announced. */}
          {/* eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex */}
          <div className="at-conversation" ref={scroller} role="log" aria-label="Conversation" tabIndex={0}>
            {conversation.state === 'loading' && <Loading what="the conversation" />}
            {conversation.state === 'error' && (
              <Notice tone="danger" title="Could not load the conversation">
                {conversation.error?.message}
              </Notice>
            )}
            {noHistory && (
              <>
                <Notice
                  title={
                    conversation.state === 'forbidden'
                      ? 'Your account cannot read this conversation'
                      : 'The conversation is not available'
                  }
                >
                  {conversation.state === 'forbidden'
                    ? 'Reaching the console backend needs access that Kubernetes RBAC has not granted you.'
                    : 'The console backend (BFF) cannot be reached. The session state and its approvals below come from Kubernetes and are live.'}
                </Notice>
                {session.spec.input && (
                  <Message from="user" author="First message" time={session.metadata.creationTimestamp} text={session.spec.input} />
                )}
              </>
            )}
            {conversation.state === 'live' && conversation.events.length === 0 && loose.length === 0 && (
              <EmptyState title="No messages yet">The conversation appears here as the agent works.</EmptyState>
            )}
            {/* One flat, keyed list: a held call's card is first shown on its own, at the end, and moves under
                its tool call when the conversation mentions it. In the same list React keeps the card (its
                focused button, its open dialog) instead of building a new one. */}
            {foldToolCalls(conversation.events).flatMap(entry => {
              if (entry.type === 'message') {
                return (
                  <Message
                    key={entry.id}
                    from={entry.role}
                    author={entry.role === 'user' ? 'You' : session.spec.agent}
                    time={entry.time}
                    text={entry.text}
                  />
                );
              }
              if (entry.type === 'status') {
                return (
                  <div className="at-status-event" key={entry.id}>
                    {clock(entry.time)} · {phaseLabel(entry.phase)}
                    {entry.message ? `: ${entry.message}` : ''}
                  </div>
                );
              }
              const approval = entry.approval ? byName.get(entry.approval) : undefined;
              return [
                <ToolCard key={entry.id} call={entry} />,
                ...(approval
                  ? [<ApprovalCard key={`approval:${approval.metadata.name}`} approval={approval} now={now} showSession={false} />]
                  : []),
              ];
            }).concat(
              loose.map(approval => (
                <ApprovalCard key={`approval:${approval.metadata.name}`} approval={approval} now={now} showSession={false} />
              ))
            )}
            {approvals.error && approvals.state === 'error' && phase === 'AwaitingApproval' && (
              <KubeErrorNotice error={approvals.error} action={`see the approvals this session waits for`} />
            )}
            {approvals.state === 'error' &&
              mirrored.map(pending => (
                <div className="at-tool-event" data-status="awaiting-approval" key={pending.name}>
                  <div className="at-tool-head">
                    <span className="at-tool-icon">
                      <ToolIcon />
                    </span>
                    <span className="at-tool-title">
                      <code>{pending.tool ?? '?'}</code>
                    </span>
                    <span className="at-muted">
                      on <code>{pending.connector ?? '?'}</code>
                    </span>
                    <Badge tone="warning" dot active="waiting">
                      Waiting for approval
                    </Badge>
                    {pending.expiresAt && (
                      <span className="at-muted">
                        expires in {duration(new Date(pending.expiresAt).getTime() - now)}
                      </span>
                    )}
                  </div>
                </div>
              ))}
          </div>
          <Composer session={session} conversation={conversation.state} allowed={canUpdate} busyAgent={busyAgent} />
        </Section>

        <div>
          <Section title="Session">
            <KeyValues
              items={[
                ['Agent', <Link key="a" to={`/agents/${namespace}/${session.spec.agent}`}>{session.spec.agent}</Link>],
                ['Namespace', namespace],
                ['Sandbox', session.status?.sandbox && <span className="at-id">{session.status.sandbox}</span>],
                ['Created', dateTime(session.metadata.creationTimestamp)],
                ['Started', dateTime(session.status?.startedAt)],
                ['Ended', session.status?.completedAt ? dateTime(session.status.completedAt) : undefined],
                ['Max duration', session.spec.limits?.maxDuration],
                ...(cancelRequested ? ([['Cancellation', 'Requested']] as [string, React.ReactNode][]) : []),
              ]}
            />
          </Section>
          <Section title="Timeline" flush>
            <ol className="at-timeline">
              {timeline(session, own, conversation.events).map((entry, index) => (
                <li key={index} data-tone={entry.tone}>
                  <span className="at-node" aria-hidden="true" />
                  <time dateTime={entry.time}>{clock(entry.time)}</time>
                  <span>{entry.label}</span>
                </li>
              ))}
            </ol>
          </Section>
          <Section title="Conditions" flush>
            <Conditions conditions={session.status?.conditions} />
          </Section>
        </div>
      </div>
      {cancelling && <CancelDialog session={session} onClose={() => setCancelling(false)} />}
      {deleting && (
        <DeleteDialog
          resource={RESOURCES.sessions}
          object={session}
          consequence="Its sandbox is stopped, calls waiting for approval are dropped and the conversation can no longer be opened from the console; the audit trail keeps its records. To end a session and keep it, cancel it instead."
          onClose={() => setDeleting(false)}
          onDeleted={() => host.navigate('/sessions')}
        />
      )}
    </Page>
  );
}
