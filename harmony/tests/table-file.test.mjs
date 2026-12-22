import test from 'node:test';
import assert from 'node:assert/strict';
import {
  DelimitedTableParser,
  detectTableDelimiter,
  isNumericCell,
  sortTableRowIndices
} from '../entry/src/main/ets/core/TableFile.ts';

test('DelimitedTableParser handles CR-only rows, chunk-split CRLF, and BOM after an empty leading chunk', () => {
  // 1. Classic CR-only line endings must split into distinct rows
  const crParser = new DelimitedTableParser(',');
  const crRows = crParser.feed('name,score\rAlice,10\rBob,20\r', true);
  assert.deepEqual(crRows, [
    ['name', 'score'],
    ['Alice', '10'],
    ['Bob', '20']
  ]);

  // 2. CRLF split across chunk boundaries must produce one row break, not duplicate empty rows
  const splitParser = new DelimitedTableParser(',');
  const part1 = splitParser.feed('a,b\r', false);
  const part2 = splitParser.feed('\n1,2\r\n3,4', true);
  assert.deepEqual(part1.concat(part2), [
    ['a', 'b'],
    ['1', '2'],
    ['3', '4']
  ]);

  // 3. UTF-8 BOM at the start of the first non-empty chunk after an empty chunk must still be stripped
  const bomParser = new DelimitedTableParser(',');
  assert.deepEqual(bomParser.feed('', false), []);
  const bomRows = bomParser.feed('\ufeffname,score\nAlice,10\n', true);
  assert.deepEqual(bomRows, [
    ['name', 'score'],
    ['Alice', '10']
  ]);
});

test('detectTableDelimiter ignores quoted delimiters and detects tab-delimited CSV headers', () => {
  assert.equal(detectTableDelimiter('report.csv', 'name,"notes;a;b;c"'), ',');
  assert.equal(detectTableDelimiter('eu.csv', 'name;"a,b,c,d"'), ';');
  assert.equal(detectTableDelimiter('pasted.csv', 'id\tname\tscore'), '\t');
  assert.equal(detectTableDelimiter('plain.csv', 'a,b,c'), ',');
});

test('TableFile rejects non-thousands comma strings as numeric and keeps mixed-type sort transitive', () => {
  // Valid numbers with proper thousands grouping or decimals
  assert.equal(isNumericCell('1,234.50'), true);
  assert.equal(isNumericCell('-12,345,678'), true);
  assert.equal(isNumericCell('0.05%'), true);
  assert.equal(isNumericCell('1e5'), true);

  // Invalid comma groupings must not parse as numbers
  assert.equal(isNumericCell('1,2,3'), false);
  assert.equal(isNumericCell('12,34'), false);
  assert.equal(isNumericCell(',,,5'), false);
  assert.equal(isNumericCell('100,'), false);

  // Mixed numeric and non-numeric values must sort with strict weak ordering regardless of input permutation
  const rows = [
    ['val'],
    ['10'],
    ['1a'],
    ['2'],
    [''],
    ['2b'],
    ['100']
  ];
  const expectedAsc = [3, 1, 6, 2, 5, 4]; // 2, 10, 100, '1a', '2b', ''
  const perm1 = sortTableRowIndices(rows, [1, 2, 3, 4, 5, 6], 0, 'asc');
  const perm2 = sortTableRowIndices(rows, [6, 5, 4, 3, 2, 1], 0, 'asc');
  const perm3 = sortTableRowIndices(rows, [2, 3, 1, 5, 6, 4], 0, 'asc');
  assert.deepEqual(perm1, expectedAsc);
  assert.deepEqual(perm2, expectedAsc);
  assert.deepEqual(perm3, expectedAsc);

  const expectedDesc = [6, 1, 3, 5, 2, 4]; // 100, 10, 2, '2b', '1a', ''
  assert.deepEqual(sortTableRowIndices(rows, [1, 2, 3, 4, 5, 6], 0, 'desc'), expectedDesc);
  assert.deepEqual(sortTableRowIndices(rows, [2, 3, 1, 5, 6, 4], 0, 'desc'), expectedDesc);
});
