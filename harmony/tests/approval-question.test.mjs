import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  APPROVAL_QUESTION_MAX, approvalCanClarify, approvalQuestionBody, approvalQuestionReady
} from '../entry/src/main/ets/core/ApprovalQuestion.ts';

// "Have a question" on an assistant-owned approval (web/src/lib/approval-question.ts, `can_clarify`).
const src = (path) => readFileSync(new URL('../entry/src/main/ets/' + path, import.meta.url), 'utf8');

test('only a card the manager prepared for questions offers it', () => {
  assert.equal(approvalCanClarify({ can_clarify: true }), true);
  assert.equal(approvalCanClarify({ interaction: { can_clarify: true } }), true);
  assert.equal(approvalCanClarify({}), false, 'older managers leave it out');
  assert.equal(approvalCanClarify({ can_clarify: 'yes' }), false);
});

test('a question is something, and at most 1,000 characters once trimmed', () => {
  assert.equal(approvalQuestionReady('   '), false);
  assert.equal(approvalQuestionReady('Why this folder?'), true);
  assert.equal(approvalQuestionReady('😀'.repeat(APPROVAL_QUESTION_MAX)), true, 'counted in code points');
  assert.equal(approvalQuestionReady('a'.repeat(APPROVAL_QUESTION_MAX + 1)), false);
  assert.equal(approvalQuestionReady(` ${'a'.repeat(APPROVAL_QUESTION_MAX)} `), true);
});

test('the request carries only the verbatim question and its message id, never a resolution', () => {
  assert.deepEqual(approvalQuestionBody(' Why? ', 'id-1'), { text: ' Why? ', client_msg_id: 'id-1' });
});

test('the card posts to /clarify and keeps Allow and Deny', () => {
  const model = src('models/ClientInteractionController.ets');
  assert.match(model, /'\/api\/v1\/interactions\/' \+ encodeURIComponent\(decision\.id\) \+ '\/clarify', 'POST'/);
  assert.match(model, /'X-Persona-Interaction-Created-At': createdAt/);
  assert.match(model, /Wire\.payload\(\['text', 'client_msg_id'\], \[text, clientMsgId\]\)/, 'the same body as approvalQuestionBody');
  const form = src('components/InteractionDecisionForm.ets');
  assert.match(form, /approvalCanClarify\(interactionRawData\(this\.request\)\)/);
  assert.match(form, /this\.agentPermissionActions\(\); this\.approvalQuestion\(\)/);
  const card = src('components/ApprovalQuestion.ets');
  assert.match(card, /if \(this\.attemptText !== question \|\| !this\.attemptId\)/, 'a retry of the same words keeps its id');
});
