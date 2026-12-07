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

// Public surface of the shared views. A shell needs: AtalayaApp and ROUTES to
// mount the views, a Host to wire them, and the client factories to build it.

export { AtalayaApp, matchRoute, ROUTES } from './routes';
export type { RouteDefinition } from './routes';
export type { Host } from './host';

// For a shell that shows something of the cluster around the views (the web console's
// count of pending approvals): the same live lists the views use.
export { HostProvider } from './host';
export { useKubeList } from './kube/hooks';
export type { LiveState } from './kube/hooks';
export type { ToolApproval } from './kube/types';
export { approvalPhase } from './views/Approvals';

export { createHttpKubeClient, resourcePath } from './kube/client';
export type { KubeFetcher } from './kube/client';
export { createMockKubeClient } from './kube/mock';
export type { MockKubeClient } from './kube/mock';
export { KubeError, RESOURCES } from './kube/types';
export type { KubeClient, Resource } from './kube/types';

export { createHttpBffClient } from './bff/client';
export type { BffFetcher } from './bff/client';
export { createMockBffClient, createUnavailableBffClient } from './bff/mock';
export { BffForbiddenError, BffUnavailableError } from './bff/types';
export type { BffClient } from './bff/types';

export { seedDemoCluster } from './demo';
