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

// The seam between the shared views and the shell that mounts them.
// Views only know this interface; the Headlamp plugin and the web console each
// implement it with their own navigation, HTTP transport and user session.

import React from 'react';
import { BffClient } from './bff/types';
import { KubeClient } from './kube/types';

export interface Host {
  /** Kubernetes API, with the user's credentials. */
  kube: KubeClient;
  /** Console backend: conversation, metrics, network activity and audit. */
  bff: BffClient;
  /** Goes to a view. `path` is one of the paths in routes.tsx, such as `/sessions/team-sre/s1`. */
  navigate(path: string): void;
  /** The URL the shell serves that path on, for real links (open in a new tab, copy). */
  href(path: string): string;
  theme: 'light' | 'dark';
  /** Colors taken from the shell's theme; they override the defaults of styles.css (`--at-*`). */
  themeTokens?: Record<string, string>;
  /**
   * Set when data is simulated, and the views say so: `all` when nothing comes
   * from a cluster, `bff` when Kubernetes is real and only the backend data is made up.
   */
  simulated?: 'all' | 'bff';
}

const HostContext = React.createContext<Host | null>(null);

export function HostProvider(props: { host: Host; children: React.ReactNode }) {
  return <HostContext.Provider value={props.host}>{props.children}</HostContext.Provider>;
}

export function useHost(): Host {
  const host = React.useContext(HostContext);
  if (!host) throw new Error('Atalaya views must be rendered inside a HostProvider');
  return host;
}
