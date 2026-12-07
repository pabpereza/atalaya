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

import { render, screen, within } from '@testing-library/react';
import { DataTable } from './components';

describe('DataTable', () => {
  const rows = [
    { name: 'a', count: 3 },
    { name: 'b', count: 5 },
  ];
  const table = (list = rows) => (
    <DataTable
      caption="Things"
      rows={list}
      rowKey={row => row.name}
      empty={<p>Nothing here</p>}
      columns={[
        { header: 'Name', cell: row => row.name },
        { header: 'Count', numeric: true, cell: row => row.count },
        { header: 'Open', pinned: true, cell: row => <button type="button">{`Open ${row.name}`}</button> },
      ]}
    />
  );

  it('is a labelled table in a region the keyboard can reach and scroll', () => {
    render(table());
    const region = screen.getByRole('group', { name: 'Things, table' });
    expect(region).toHaveAttribute('tabindex', '0');
    const element = within(region).getByRole('table', { name: 'Things' });
    expect(within(element).getAllByRole('columnheader').map(th => th.textContent)).toEqual(['Name', 'Count', 'Open']);
    expect(within(element).getAllByRole('row')).toHaveLength(3);
  });

  it('writes the name of the column in every cell, for the layout that shows each row as a card', () => {
    render(table());
    const cells = within(screen.getAllByRole('row')[1]).getAllByRole('cell');
    expect(cells.map(cell => cell.getAttribute('data-label'))).toEqual(['Name', 'Count', 'Open']);
    // Numbers are set apart, and the column that opens the row is the one that stays in sight.
    expect(cells.map(cell => cell.className)).toEqual(['', 'at-num', 'at-pin']);
    // Laid out as blocks, the table says what it is by itself: the roles are written out.
    expect(screen.getByRole('table')).toHaveAttribute('role', 'table');
    expect(cells[0]).toHaveAttribute('role', 'cell');
  });

  it('shows the empty state instead of an empty table', () => {
    render(table([]));
    expect(screen.getByText('Nothing here')).toBeInTheDocument();
    expect(screen.queryByRole('table')).not.toBeInTheDocument();
  });
});
