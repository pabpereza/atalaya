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

// The mark of Atalaya and the pictograms of the console's navigation, drawn
// here as inline SVG: nothing is loaded from elsewhere and nothing is borrowed
// from another product.

import React from 'react';

/**
 * A watchtower ("atalaya") with a beacon on top and its beam. The tower takes
 * the color of the text around it; the beacon is always amber. With `beam`
 * set to false only the beacon is drawn, for places such as the sign-in page
 * where an animated beam of their own leaves it.
 */
export function Logo(props: { size?: number; beam?: boolean }) {
  const size = props.size ?? 28;
  const beam = props.beam ?? true;
  const id = React.useId().replace(/[^a-zA-Z0-9]/g, '');
  return (
    <svg width={size} height={size} viewBox="0 0 48 48" aria-hidden="true" focusable="false">
      {beam && (
        <>
          <defs>
            <linearGradient id={`beam-${id}`} x1="0" y1="0" x2="1" y2="0">
              <stop offset="0" stopColor="#f5b942" stopOpacity="0.95" />
              <stop offset="1" stopColor="#f5b942" stopOpacity="0" />
            </linearGradient>
          </defs>
          <path d="M19 10.5L47 2v19z" fill={`url(#beam-${id})`} />
        </>
      )}
      <circle cx="17" cy="10.5" r="4" fill="#f5b942" />
      <path
        fill="currentColor"
        fillRule="evenodd"
        d="M7 18h4v3h4v-3h4v3h4v-3h4v8H7zM10.2 28h13.6l2.7 18h-19zM14.4 46v-6.2a2.6 2.6 0 015.2 0V46z"
      />
    </svg>
  );
}

function Icon(props: { children: React.ReactNode; size?: number }) {
  const size = props.size ?? 18;
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.7"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
    >
      {props.children}
    </svg>
  );
}

/** Pictogram of each entry of the navigation, by the id of its route. */
export const NAV_ICONS: Record<string, React.ReactNode> = {
  overview: (
    <Icon>
      <path d="M4 4h7v9H4zM13 4h7v5h-7zM13 12h7v8h-7zM4 16h7v4H4z" />
    </Icon>
  ),
  sessions: (
    <Icon>
      <path d="M5 5h14a1 1 0 011 1v9a1 1 0 01-1 1h-7.5L8 20v-4H5a1 1 0 01-1-1V6a1 1 0 011-1z" />
      <path d="M8 9.5h8M8 12.5h5" />
    </Icon>
  ),
  approvals: (
    <Icon>
      <rect x="4" y="4" width="16" height="16" rx="3" />
      <path d="M8 12.5l3 3 5-6" />
    </Icon>
  ),
  agents: (
    <Icon>
      <rect x="5" y="8" width="14" height="11" rx="3" />
      <path d="M12 8V4.5M9.5 13v1.5M14.5 13v1.5M2.5 12.5v3M21.5 12.5v3" />
    </Icon>
  ),
  connectors: (
    <Icon>
      <path d="M9 3v5M15 3v5M6 8h12v3a6 6 0 01-12 0zM12 17v4" />
    </Icon>
  ),
  schedules: (
    <Icon>
      <rect x="4" y="5" width="16" height="15" rx="2" />
      <path d="M4 9.5h16M8.5 3v4M15.5 3v4M12 12.5v3l2 1.5" />
    </Icon>
  ),
  models: (
    <Icon>
      <rect x="7" y="7" width="10" height="10" rx="2" />
      <path d="M10 3v4M14 3v4M10 17v4M14 17v4M3 10h4M3 14h4M17 10h4M17 14h4" />
    </Icon>
  ),
  policies: (
    <Icon>
      <path d="M5 4h14v16H5z" />
      <path d="M8.5 9h7M8.5 12.5h7M8.5 16h4" />
      <path d="M16 15.5l1.3 1.3 2.2-2.6" />
    </Icon>
  ),
  security: (
    <Icon>
      <path d="M12 3l7 3v5.5c0 4.3-2.9 7.7-7 9.5-4.1-1.8-7-5.2-7-9.5V6z" />
      <path d="M9 12l2.2 2.2L15 10.5" />
    </Icon>
  ),
  network: (
    <Icon>
      <circle cx="6" cy="6" r="2.3" />
      <circle cx="18" cy="6" r="2.3" />
      <circle cx="12" cy="18" r="2.3" />
      <path d="M8.3 6h7.4M7.1 8l3.8 7.9M16.9 8l-3.8 7.9" />
    </Icon>
  ),
  usage: (
    <Icon>
      <path d="M3.5 20h17M6.5 20v-8M12 20V5M17.5 20v-5" />
    </Icon>
  ),
  audit: (
    <Icon>
      <path d="M7 3h8l4 4v14H7zM15 3v4h4M10 12h6M10 16h6" />
    </Icon>
  ),
};

export const SunIcon = () => (
  <Icon size={16}>
    <circle cx="12" cy="12" r="4" />
    <path d="M12 2.5v2.5M12 19v2.5M2.5 12H5M19 12h2.5M5.3 5.3l1.8 1.8M16.9 16.9l1.8 1.8M5.3 18.7l1.8-1.8M16.9 7.1l1.8-1.8" />
  </Icon>
);

export const MoonIcon = () => (
  <Icon size={16}>
    <path d="M20 14.5A8.5 8.5 0 019.5 4a8.5 8.5 0 1010.5 10.5z" />
  </Icon>
);

export const SignOutIcon = () => (
  <Icon size={16}>
    <path d="M14 4h5v16h-5M10 8l-4 4 4 4M6 12h9" />
  </Icon>
);

/** The button of the folded navigation: three lines, or a cross while it is open. */
export const MenuIcon = (props: { open: boolean }) => (
  <Icon size={16}>{props.open ? <path d="M6 6l12 12M18 6L6 18" /> : <path d="M4 7h16M4 12h16M4 17h16" />}</Icon>
);
