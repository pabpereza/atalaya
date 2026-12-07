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

// The views live in web/packages/views and are shared with the standalone web
// console. This file is the only place the plugin reaches into that
// package, so the rest of the plugin imports from here.

export {
  AtalayaApp,
  createHttpBffClient,
  createHttpKubeClient,
  ROUTES,
} from '../../web/packages/views/src';
export type { BffFetcher, Host, KubeFetcher } from '../../web/packages/views/src';
