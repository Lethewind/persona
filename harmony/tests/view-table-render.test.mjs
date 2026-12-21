import assert from 'node:assert/strict';
import test from 'node:test';
import {
  activeViewTableSort, cycleViewTableSort, resolveViewTable, UNSORTED_VIEW_TABLE, viewTableRowOrder,
} from '../entry/src/main/ets/core/ViewTableRender.ts';

test('sort cycles through ascending, descending, and the original order without moving cell styles', () => {
  const source = {
    type: 'table',
    columns: [{ title: 'Route' }, { title: 'Delay', align: 'end' }],
    rows: [['Harbor', '12'], ['Central', '2'], ['Market', '2'], ['Lakeside', '']],
    sortable: true,
    cell_styles: [
      { row: 0, col: 1, tone: 'caution' },
      { row: 1, col: 0, badge: { text: 'Ready', tone: 'positive' } },
      { row: 2, col: 0, tone: 'danger', badge: { text: 'Check', color: 'red' } },
    ],
  };
  const table = resolveViewTable(source, {});
  const asc = cycleViewTableSort(table, UNSORTED_VIEW_TABLE, 1);
  const desc = cycleViewTableSort(table, asc, 1);
  const reset = cycleViewTableSort(table, desc, 1);
  const visibleCells = (sort) => viewTableRowOrder(table, sort).map((row) => [
    table.table.rows[row][0],
    table.stylesByRow.get(row)?.get(0)?.badge?.text,
    table.stylesByRow.get(row)?.get(1)?.tone,
  ]);

  assert.equal(asc.direction, 'asc');
  assert.equal(desc.direction, 'desc');
  assert.equal(reset.direction, 'none');
  assert.deepEqual(visibleCells(asc), [
    ['Central', 'Ready', undefined], ['Market', 'Check', undefined],
    ['Harbor', undefined, 'caution'], ['Lakeside', undefined, undefined],
  ]);
  assert.deepEqual(visibleCells(desc), [
    ['Harbor', undefined, 'caution'], ['Central', 'Ready', undefined],
    ['Market', 'Check', undefined], ['Lakeside', undefined, undefined],
  ]);
  assert.deepEqual(viewTableRowOrder(table, reset), [0, 1, 2, 3]);
  assert.equal(cycleViewTableSort(table, desc, 0).direction, 'asc');
  assert.deepEqual(source.rows.map((row) => row[0]), ['Harbor', 'Central', 'Market', 'Lakeside']);
});

test('mixed sort compares signed decimals, percent values and grouped numbers numerically', () => {
  const table = resolveViewTable({
    columns: [{ title: 'Value' }],
    rows: [['10%'], ['11 apples'], ['-1.25%'], ['1,100'], ['2%'], ['']],
    sortable: true,
  }, {});
  const asc = cycleViewTableSort(table, UNSORTED_VIEW_TABLE, 0);
  assert.deepEqual(viewTableRowOrder(table, asc), [2, 4, 0, 3, 1, 5]);
  const desc = cycleViewTableSort(table, asc, 0);
  assert.deepEqual(viewTableRowOrder(table, desc), [1, 3, 0, 4, 2, 5]);
});

test('a live row update retains the selected sort and a replaced column clears it', () => {
  const source = { columns: [{ title: 'Delay' }], rows: [['3'], ['2']], sortable: true };
  const table = resolveViewTable(source, {});
  const sort = cycleViewTableSort(table, UNSORTED_VIEW_TABLE, 0);
  const updated = resolveViewTable({ ...source, rows: [['1'], ['4']] }, {});
  const newColumn = resolveViewTable({ ...source, columns: [{ title: 'Count' }] }, {});
  const legacy = resolveViewTable({ columns: source.columns, rows: source.rows }, {});

  assert.deepEqual(viewTableRowOrder(table, sort), [1, 0]);
  assert.deepEqual(viewTableRowOrder(updated, sort), [0, 1]);
  assert.equal(activeViewTableSort(newColumn, sort), UNSORTED_VIEW_TABLE);
  assert.equal(activeViewTableSort(legacy, sort), UNSORTED_VIEW_TABLE);
  assert.equal(cycleViewTableSort(legacy, sort, 0), UNSORTED_VIEW_TABLE);
});

test('styles skip invalid indices and bound badge text reads the current model', () => {
  const source = {
    columns: [{ title: 'Status' }],
    rows: [['First'], null, ['Third']],
    cell_styles: [
      { row: 0, col: 1, tone: 'positive' },
      { row: 0.5, col: 0, tone: 'positive' },
      { row: 1, col: 0, tone: 'danger' },
      { row: 2, col: 0, badge: { text: { $expr: ['get', 'status'] }, tone: 'positive' } },
      { row: 2, col: 0, badge: { text: 'Duplicate' } },
      { row: 6, col: 0, tone: 'danger' },
    ],
  };
  const options = { nowMs: () => 0 };
  const initial = resolveViewTable(source, { status: 'Waiting' }, options);
  const updated = resolveViewTable(source, { status: 'Complete' }, options);
  assert.deepEqual([...updated.stylesByRow.keys()], [2]);
  assert.equal(initial.stylesByRow.get(2).get(0).badge.text, 'Waiting');
  assert.deepEqual(updated.stylesByRow.get(2).get(0).badge, { text: 'Complete', tone: 'positive', color: '' });
});

test('cell styles evaluate bindable tone expressions and validate badge colors against the palette allowlist', () => {
  const source = {
    columns: [{ title: 'Metric' }, { title: 'State' }],
    rows: [['Latency', 'ok']],
    cell_styles: [
      {
        row: 0,
        col: 0,
        tone: { $expr: ['if', ['gt', ['get', 'ms'], 200], 'danger', 'positive'] }
      },
      {
        row: 0,
        col: 1,
        badge: {
          text: 'Status',
          tone: { $expr: ['get', 'tone'] },
          color: { $expr: ['get', 'badgeColor'] }
        }
      }
    ]
  };
  const options = { nowMs: () => 0 };

  const healthy = resolveViewTable(source, { ms: 80, tone: 'positive', badgeColor: 'teal' }, options);
  assert.equal(healthy.stylesByRow.get(0).get(0).tone, 'positive');
  assert.deepEqual(healthy.stylesByRow.get(0).get(1).badge, { text: 'Status', tone: 'positive', color: 'teal' });

  const degraded = resolveViewTable(source, { ms: 450, tone: 'danger', badgeColor: '#ff0000' }, options);
  assert.equal(degraded.stylesByRow.get(0).get(0).tone, 'danger');
  assert.deepEqual(degraded.stylesByRow.get(0).get(1).badge, { text: 'Status', tone: 'danger', color: '' });
});
