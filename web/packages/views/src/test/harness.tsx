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

import { render } from '@testing-library/react';
import { BffClient } from '../bff/types';
import { createMockBffClient } from '../bff/mock';
import { seedDemoCluster } from '../demo';
import { Host } from '../host';
import { createMockKubeClient, MockKubeClient } from '../kube/mock';
import { AtalayaApp } from '../routes';

export const NOW = Date.now();

export interface Harness {
  kube: MockKubeClient;
  bff: BffClient;
  /** Paths the views navigated to, in order. */
  visited: string[];
  host: Host;
}

/** A Host over the simulated clients, seeded with the demo cluster. */
export function createHarness(options: { bff?: BffClient; seed?: boolean } = {}): Harness {
  const kube = createMockKubeClient();
  if (options.seed !== false) seedDemoCluster(kube, NOW);
  const bff = options.bff ?? createMockBffClient({ now: NOW, replyDelayMs: 0 });
  const visited: string[] = [];
  const host: Host = {
    kube,
    bff,
    navigate: path => void visited.push(path),
    href: path => `#${path}`,
    theme: 'light',
  };
  return { kube, bff, visited, host };
}

export function renderView(path: string, harness = createHarness()) {
  return { ...harness, ...render(<AtalayaApp host={harness.host} path={path} />) };
}
