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

import { act, render, screen, waitFor } from '@testing-library/react';
import { HostProvider } from '../host';
import { createHarness } from '../test/harness';
import { POLL_MS, useKubeList } from './hooks';
import { RESOURCES, Resource } from './types';

function Count(props: { resource: Resource; label: string }) {
  const list = useKubeList(props.resource);
  return (
    <span>
      {props.label}: {list.state} {list.items.length}
    </span>
  );
}

// Live lists: one list and one watch per resource and namespace, whoever shows them; and,
// where the transport limits connections (Headlamp over HTTP/1.1), never more watches than allowed.
describe('useKubeList', () => {
  it('shares one list and one watch between the views that show the same resource', async () => {
    const harness = createHarness();
    const list = vi.spyOn(harness.kube, 'list');
    const watch = vi.spyOn(harness.kube, 'watch');
    render(
      <HostProvider host={harness.host}>
        <Count resource={RESOURCES.agents} label="a" />
        <Count resource={RESOURCES.agents} label="b" />
        <Count resource={RESOURCES.agents} label="c" />
      </HostProvider>
    );
    await waitFor(() => expect(screen.getByText('c: live 3')).toBeInTheDocument());
    expect(list).toHaveBeenCalledTimes(1);
    expect(watch).toHaveBeenCalledTimes(1);
    // A change reaches all of them through the one watch.
    act(() => harness.kube.put(RESOURCES.agents, { metadata: { name: 'new', namespace: 'team-sre' }, spec: { image: 'x' } }));
    expect(screen.getByText('a: live 4')).toBeInTheDocument();
    expect(screen.getByText('b: live 4')).toBeInTheDocument();
  });

  it('opens no more watches than the client allows, and keeps the rest fresh by listing again', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const harness = createHarness();
      harness.kube.maxWatches = 2;
      const watch = vi.spyOn(harness.kube, 'watch');
      const list = vi.spyOn(harness.kube, 'list');
      const view = render(
        <HostProvider host={harness.host}>
          <Count resource={RESOURCES.agents} label="agents" />
          <Count resource={RESOURCES.sessions} label="sessions" />
          <Count resource={RESOURCES.grants} label="grants" />
        </HostProvider>
      );
      await waitFor(() => expect(screen.getByText('grants: live 3')).toBeInTheDocument());
      expect(watch).toHaveBeenCalledTimes(2);
      // The third is listed again a while later: a new grant shows up without a watch.
      act(() => harness.kube.put(RESOURCES.grants, { metadata: { name: 'later' }, spec: { connector: 'c' } }));
      expect(screen.getByText('grants: live 3')).toBeInTheDocument();
      const before = list.mock.calls.length;
      await act(async () => {
        await vi.advanceTimersByTimeAsync(POLL_MS + 10);
      });
      expect(list.mock.calls.length).toBeGreaterThan(before);
      expect(screen.getByText('grants: live 4')).toBeInTheDocument();

      // When a view leaves, its watch goes to the list that was waiting.
      view.rerender(
        <HostProvider host={harness.host}>
          <Count resource={RESOURCES.sessions} label="sessions" />
          <Count resource={RESOURCES.grants} label="grants" />
        </HostProvider>
      );
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000);
      });
      expect(watch).toHaveBeenCalledTimes(3);
      expect(watch.mock.calls[2][0]).toBe(RESOURCES.grants);
    } finally {
      vi.useRealTimers();
    }
  });
});
