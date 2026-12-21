import test from 'node:test';
import assert from 'node:assert/strict';

import {
  isSafeHarmonyShareFileUri,
  sanitizeShareUrl
} from '../entry/src/main/ets/core/HarmonySharePayload.ts';

test('HarmonySharePayload preserves valid %20/%25 URIs while rejecting unsafe controls, authority spaces, and deep encodings', () => {
  assert.equal(
    sanitizeShareUrl('https://example.com/docs/Q4%20Report.pdf'),
    'https://example.com/docs/Q4%20Report.pdf'
  );
  assert.equal(
    sanitizeShareUrl('https://example.com/search?q=hello%20world'),
    'https://example.com/search?q=hello%20world'
  );
  assert.equal(
    sanitizeShareUrl('persona://open?dest=agents&q=hello%20world'),
    'persona://open?dest=agents&q=hello%20world'
  );
  assert.equal(
    sanitizeShareUrl('https://example.com/sales-10%25.pdf'),
    'https://example.com/sales-10%25.pdf'
  );
  assert.equal(
    sanitizeShareUrl('https://example.com/save-10%25aa.pdf'),
    'https://example.com/save-10%25aa.pdf'
  );

  // Encoded whitespace/control chars in authority or control chars/backslashes anywhere remain rejected
  assert.equal(sanitizeShareUrl('https://exa%20mple.com/ok'), '');
  assert.equal(sanitizeShareUrl('https://user%40evil.example/path'), '');
  assert.equal(sanitizeShareUrl('https://example.com/a%0d%0ab'), '');
  assert.equal(sanitizeShareUrl('https://example.com/a%09b'), '');
  assert.equal(sanitizeShareUrl('https://example.com/a%5cb'), '');
  assert.equal(sanitizeShareUrl('https://example.com/a%00b'), '');
  assert.equal(sanitizeShareUrl('https://example.com/%252525252561'), '');
  assert.equal(sanitizeShareUrl('https://example.com/bad%zz'), '');
});

test('HarmonySharePayload file URI validation preserves valid %25 names and canonicalizes paths before forbidden-directory checks', () => {
  assert.equal(
    isSafeHarmonyShareFileUri('file://docs/storage/Users/currentUser/report%25.pdf'),
    true
  );
  assert.equal(
    isSafeHarmonyShareFileUri('file://media/Photo/1/10%25aa.png'),
    true
  );
  assert.equal(
    isSafeHarmonyShareFileUri('file://com.example.persona/data/storage/el2/base/report%25.pdf', 'com.example.persona'),
    true
  );

  // %25-assisted traversal and duplicate-slash/dot-segment protected paths are rejected
  assert.equal(
    isSafeHarmonyShareFileUri('file://docs/100%25%2F%252e%252e%2Fetc%2Fpasswd'),
    false
  );
  assert.equal(
    isSafeHarmonyShareFileUri('file://docs/data//local/tmp/secret'),
    false
  );
  assert.equal(
    isSafeHarmonyShareFileUri('file://docs/data/./local/tmp/secret'),
    false
  );
  assert.equal(
    isSafeHarmonyShareFileUri('file://docs/data//system/config'),
    false
  );
  assert.equal(
    isSafeHarmonyShareFileUri('file://docs/bad%zz.pdf'),
    false
  );
});
