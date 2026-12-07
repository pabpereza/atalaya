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

// Atalaya console as a Headlamp plugin. The views are the shared ones
// of web/packages/views; this file only wires them into Headlamp:
// sidebar, routes, theme, and requests through Headlamp's backend with the
// signed-in user's credentials. Headlamp already provides authentication and the
// generic resource views, so none of that is reimplemented here.

import { registerRoute, registerSidebarEntry } from '@kinvolk/headlamp-plugin/lib';
import { useTheme } from '@mui/material';
import React from 'react';
import { useHistory, useLocation } from 'react-router-dom';
import { bffFetcher, clusterFromPath, headlampPath, kubeFetcher, ROUTE_PREFIX, viewPath } from './host';
import { AtalayaApp, createHttpBffClient, createHttpKubeClient, Host, ROUTES } from './views';

function PluginView() {
  const location = useLocation();
  const history = useHistory();
  const theme = useTheme();
  const cluster = clusterFromPath(location.pathname) ?? 'main';

  // The clients are kept while the cluster is the same: live lists must not restart on every render.
  const clients = React.useMemo(
    () => ({
      // Headlamp is served over HTTP/1.1, where the browser opens at most six connections to it and every
      // watch holds one: the views keep to three watches, and refresh what is beyond them by listing again.
      kube: createHttpKubeClient(kubeFetcher(cluster), { maxWatches: 3 }),
      // The BFF, as an aggregated API of the cluster. Nothing is simulated in the plugin: what the
      // backend does not serve, the views show as missing.
      bff: createHttpBffClient(bffFetcher(cluster)),
    }),
    [cluster]
  );

  const mode = theme.palette.mode;
  const palette = theme.palette;
  const host = React.useMemo<Host>(
    () => ({
      ...clients,
      navigate: path => history.push(headlampPath(cluster, path)),
      href: path => history.createHref({ pathname: headlampPath(cluster, path) }),
      theme: mode,
      // The views take their base colors from Headlamp's theme, whichever one is active.
      themeTokens: {
        '--at-surface': palette.background.paper,
        '--at-text': palette.text.primary,
        '--at-border': palette.divider,
      },
    }),
    [clients, cluster, history, mode, palette]
  );

  return <AtalayaApp host={host} path={viewPath(location.pathname)} />;
}

const ICONS: Record<string, string> = {
  overview: 'mdi:view-dashboard-outline',
  sessions: 'mdi:message-processing-outline',
  approvals: 'mdi:check-decagram-outline',
  agents: 'mdi:robot-outline',
  security: 'mdi:shield-check-outline',
  network: 'mdi:lan',
  usage: 'mdi:chart-bar',
  connectors: 'mdi:power-plug-outline',
  policies: 'mdi:shield-key-outline',
  schedules: 'mdi:calendar-clock-outline',
  models: 'mdi:brain',
  audit: 'mdi:clipboard-text-clock-outline',
};

const sidebarName = (section: string) => (section === 'overview' ? 'atalaya' : `atalaya-${section}`);

registerSidebarEntry({
  parent: null,
  name: 'atalaya',
  label: 'Atalaya',
  url: ROUTE_PREFIX,
  icon: 'mdi:tower-fire',
});

for (const route of ROUTES) {
  if (route.navigation && route.id !== 'overview') {
    registerSidebarEntry({
      parent: 'atalaya',
      name: sidebarName(route.section),
      label: route.label,
      url: ROUTE_PREFIX + route.path,
      icon: ICONS[route.id],
    });
  }
  registerRoute({
    path: route.path === '/' ? ROUTE_PREFIX : ROUTE_PREFIX + route.path,
    sidebar: sidebarName(route.section),
    name: `atalaya-${route.id}`,
    exact: true,
    component: () => <PluginView />,
  });
}
