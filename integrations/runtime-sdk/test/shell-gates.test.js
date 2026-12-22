import test from 'node:test'
import assert from 'node:assert/strict'
import { extractShellGates, matchShellGate } from '../lib/shell-gates.js'

const gates = extractShellGates([
  { name: 'mail_send', shell: ['send-mail', 'scripts/mail.py'] },
])

test('matchShellGate detects POSIX shell -c option ordering, clusters, standalone +, and zsh options', () => {
  const bypassed = [
    "sh -c -- 'send\"\"-mail --to alice'",
    "bash -lc -- 'send\"\"-mail --to alice'",
    "sh -c - 'send\"\"-mail --to alice'",
    "sh -c -e 'send\"\"-mail --to alice'",
    "bash -c -l 'send\"\"-mail --to alice'",
    "sh -c -u -o pipefail 'send\"\"-mail --to alice'",
    "sh -o errexit -c 'send\"\"-mail --to alice'",
    "bash -o pipefail -c 'send\"\"-mail --to alice'",
    "sh +e -c 'send\"\"-mail --to alice'",
    "sh +o noglob -c 'send\"\"-mail --to alice'",
    "bash --rcfile /dev/null -c 'send\"\"-mail --to alice'",
    "bash --init-file /tmp/rc --norc -c 'send\"\"-mail --to alice'",
    "bash -O extglob -c 'send\"\"-mail --to alice'",
    "bash +O extglob -c 'send\"\"-mail --to alice'",
    "sh -co errexit 'send\"\"-mail --to alice'",
    "sh -oc errexit 'send\"\"-mail --to alice'",
    "bash -Oc extglob 'send\"\"-mail --to alice'",
    "bash -oo errexit noglob -c 'send\"\"-mail --to alice'",
    "bash -c -oo errexit noglob 'send\"\"-mail --to alice'",
    "bash -c -OO extglob nullglob 'send\"\"-mail --to alice'",
    "ksh -oc 'send\"\"-mail --to alice'",
    "ksh -o -c 'send\"\"-mail --to alice'",
    "ksh +o -c 'send\"\"-mail --to alice'",
    "ksh -o c 'send\"\"-mail --to alice'",
    "ksh +o c 'send\"\"-mail --to alice'",
    "ksh +oc 'send\"\"-mail --to alice'",
    "ksh -o - 'send\"\"-mail --to alice'",
    "ksh +o - 'send\"\"-mail --to alice'",
    "ksh -o - -c 'send\"\"-mail --to alice'",
    "ksh -o - -- 'send\"\"-mail --to alice'",
    "ksh -o -- 'send\"\"-mail --to alice'",
    "ksh -co -o noglob 'send\"\"-mail --to alice'",
    "ksh -co -c 'send\"\"-mail --to alice'",
    "ksh -oerrexit -o noglob -oc 'send\"\"-mail --to alice'",
    "ksh 'send\"\"-mail --to alice'",
    "ksh -o noglob 'send\"\"-mail --to alice'",
    "ksh -onoclobber 'send\"\"-mail --to alice'",
    "ksh -- 'send\"\"-mail --to alice'",
    "ksh -s +s 'send\"\"-mail --to alice'",
    "ksh -s +s -- 'send\"\"-mail --to alice'",
    "ksh -o noglob -s +s 'send\"\"-mail --to alice'",
    "sh -oerrexit -c 'send\"\"-mail --to alice'",
    "zsh -O -c 'send\"\"-mail --to alice'",
    "zsh -c -O 'send\"\"-mail --to alice'",
    "zsh -Oc 'send\"\"-mail --to alice'",
    "zsh -0 -c 'send\"\"-mail --to alice'",
    "zsh -c -0 'send\"\"-mail --to alice'",
    "zsh --emulate csh -c 'send\"\"-mail --to alice'",
    "sh + -c 'send\"\"-mail --to alice'",
    "bash + -c 'send\"\"-mail --to alice'",
    "dash + -c 'send\"\"-mail --to alice'",
    "sh -c + 'send\"\"-mail --to alice'",
    "zsh -c + 'send\"\"-mail --to alice'",
    "ksh -c + 'send\"\"-mail --to alice'",
    "env FOO=1 /bin/sh -o errexit -c -- 'send\"\"-mail --to alice'",
    "bash -c 'echo ok' && sh -c -- 'send\"\"-mail --to alice'",
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }
})

test('matchShellGate detects unquoted command-substitution and line-continuation word/token joining', () => {
  const bypassed = [
    'send$()-mail --to alice',
    'send$(true)-mail --to alice',
    'send$(:)-mail --to alice',
    'send``-mail --to alice',
    'send`true`-mail --to alice',
    'send\\\n-mail --to alice',
    '"send\\\n-mail" --to alice',
    'send$\\\n(true)-mail --to alice',
    '"send$\\\n(true)-mail" --to alice',
    'echo "$\\\n(send""-mail)"',
    "$\\\n'send\\x2dmail' --to alice",
    "sh -c $\\\n'send\\x2dmail'",
    'echo $($\\\n\'send\\x2dmail\')',
    'sh -c $(true) \'send""-mail --to alice\'',
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }
})

test('matchShellGate detects locale-quoted strings and POSIX backtick escape sequences', () => {
  const bypassed = [
    '$"send"-mail --to alice',
    'send$""-mail --to alice',
    '$\\\n"send"-mail --to alice',
    'bash $"-c" \'$"send"-mail --to alice\'',
    'echo "`send\\"\\"-mail --to alice`"',
    'echo `\\$\'send\\\\x2dmail\' --to alice`',
    'echo `send\\\\\n-mail --to alice`',
    'echo `send\\`true\\`-mail --to alice`',
    'echo "`\\$\'send\\\\x2dmail\' --to alice`"',
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }
})

test('matchShellGate detects redirections before and after shell -c without false positives', () => {
  const bypassed = [
    "sh </dev/null -c 'send\"\"-mail --to alice'",
    "sh < /dev/null -c 'send\"\"-mail --to alice'",
    "bash 2>/dev/null -c 'send\"\"-mail --to alice'",
    "bash 2>&1 -c 'send\"\"-mail --to alice'",
    "bash 2>&- -c 'send\"\"-mail --to alice'",
    "bash &>/dev/null -c 'send\"\"-mail --to alice'",
    "bash &>>/dev/null -c 'send\"\"-mail --to alice'",
    "zsh >/dev/null -c 'send\"\"-mail --to alice'",
    "sh -c </dev/null 'send\"\"-mail --to alice'",
    "bash -c 2>/dev/null 'send\"\"-mail --to alice'",
    "bash -c 2>&1 'send\"\"-mail --to alice'",
    "sh </dev/null>/tmp/out -c 'send\"\"-mail --to alice'",
    "sh -o errexit </dev/null -c -- 2>/dev/null 'send\"\"-mail --to alice'",
    "bash <<<hi -c 'send\"\"-mail --to alice'",
    "sh <<EOF -c 'send\"\"-mail --to alice'\nhi\nEOF",
    "ksh </dev/null 'send\"\"-mail --to alice'",
    "bash {fd}>/dev/null -c 'send\"\"-mail --to alice'",
    "bash < <(echo hi) -c 'send\"\"-mail --to alice'",
    "bash -c 'echo ok' >/dev/null && sh 2>/dev/null -c 'send\"\"-mail --to alice'",
    "bash < <(send\"\"-mail --to alice) -c 'echo ok'",
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }

  const safe = [
    "sh </dev/null -c 'echo ok'",
    "bash 2>/dev/null -c 'echo ok'",
    "sh 2>/dev/null script.sh -c 'send\"\"-mail --to alice'",
    "sh '2'>/dev/null -c 'send\"\"-mail --to alice'",
    "bash <(echo ok) -c 'send\"\"-mail --to alice'",
    "sh -c 2>&1",
  ]
  for (const cmd of safe) {
    assert.equal(matchShellGate(cmd, gates), undefined, `unexpected gate hit for: ${cmd}`)
  }
})

test('matchShellGate preserves non-matching shell invocations without false positives', () => {
  const safe = [
    "sh -c 'echo ok'",
    "bash -o pipefail -c -- 'echo ok'",
    "sh -- -c 'send\"\"-mail --to alice'",
    "sh - -c 'send\"\"-mail --to alice'",
    "sh script.sh -c 'send\"\"-mail --to alice'",
    "sh -o c 'send\"\"-mail --to alice'",
    "ksh -o -- -c 'send\"\"-mail --to alice'",
    "ksh script.sh -c 'send\"\"-mail --to alice'",
    "ksh -o noglob script.sh",
    "ksh -onoclobber script.sh",
    "ksh -s 'send\"\"-mail --to alice'",
    "ksh +s -s 'send\"\"-mail --to alice'",
    "'send\\\n-mail' --to alice",
    'send\\\r\n-mail --to alice',
    'send\\\\\n-mail --to alice',
    'sh -c --',
    'sh -o',
    'echo my-send-mail-helper',
    'bash -c "echo my-send-mail-helper"',
    'echo $"my-send-mail-helper"',
    'echo "`echo my-send-mail-helper`"',
    'ls -la',
  ]
  for (const cmd of safe) {
    assert.equal(matchShellGate(cmd, gates), undefined, `unexpected gate hit for: ${cmd}`)
  }
})

test('matchShellGate handles shell comments, heredocs, and case patterns inside $(...) without bypasses', () => {
  const bypassed = [
    'echo ok # "\nsend\'-\'mail --to alice',
    "echo ok # '\nsend\"-\"mail --to alice",
    'cat <<EOF\n"\nEOF\nsend\'-\'mail --to alice',
    "cat <<'EOF'\n'\nEOF\nsend\"-\"mail --to alice",
    'cat <<-EOF\n"\n\tEOF\nsend\'-\'mail --to alice',
    'cat <<EOF\n$(send\'-\'mail --to alice)\nEOF',
    'echo "$(# comment )\nsend\'-\'mail --to alice)"',
    'echo "$(cat <<EOF\n)\nEOF\nsend\'-\'mail --to alice)"',
    'echo "$(case x in x) echo "x"; send\'-\'mail --to alice ;; esac)"',
    'echo "$(case x in a|b) echo "x"; send\'-\'mail --to alice ;; esac)"',
    'echo "$(case x in (x) echo "x"; send\'-\'mail --to alice ;; esac)"',
    'echo "$(case "x" in x) echo "x"; send\'-\'mail --to alice; esac)"',
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }

  const safe = [
    'echo ok # "comment"\necho done',
    "cat <<'EOF'\nsend\"\"-mail --to alice\nEOF\necho done",
    'echo "$(case x in x) echo "ok" ;; esac)"',
    'echo foo#bar',
  ]
  for (const cmd of safe) {
    assert.equal(matchShellGate(cmd, gates), undefined, `unexpected gate hit for: ${cmd}`)
  }
})

test('matchShellGate handles double-quoted parameter expansion without quote desync', () => {
  const bypassed = [
    'echo "${x:-"\'"}"; send""-mail --to alice',
    'echo "${x:-"${y:-"\'"}"}"; send""-mail --to alice',
    'echo "$\\\n{x:-"\'"}"; send""-mail --to alice',
    'echo $"${x:-"\'"}"; send""-mail --to alice',
    'echo "${x:-"a}"}"; send""-mail --to alice',
    'echo "${x:-"\' $(send""-mail --to alice)"}"',
    'echo "${x:-"\' `send""-mail --to alice`"}"',
    'echo "$(echo "${x:-")"}" ; send""-mail --to alice)"',
    'echo "$(echo "${x:-"${y:-")"}"}" ; send""-mail --to alice)"',
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }

  const safe = [
    'echo "${x:-"my-send-mail-helper"}"',
    'echo "${x:-"\'"}"; echo ok',
    'echo "$(echo "${x:-")"}" ; echo ok)"',
  ]
  for (const cmd of safe) {
    assert.equal(matchShellGate(cmd, gates), undefined, `unexpected gate hit for: ${cmd}`)
  }
})

test('matchShellGate inspects heredoc and here-string stdin fed to shell interpreters without false positives', () => {
  const bypassed = [
    "bash <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    'sh <<EOF\nsend""-mail --to alice\nEOF',
    "zsh <<-'EOF'\n\tsend\"\"-mail --to alice\n\tEOF",
    "bash -e <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash -s arg1 <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash -s -- arg1 <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "sh -- <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "<<'EOF' bash\nsend\"\"-mail --to alice\nEOF",
    "bash 0<<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "env FOO=1 /bin/sh <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash <<< 'send\"\"-mail --to alice'",
    "sh -e <<< \"send''-mail --to alice\"",
    "bash 0<<< 'send\"\"-mail --to alice'",
    "<<< 'send\"\"-mail --to alice' bash",
    "bash <<< $'send\\x2dmail --to alice'",
    "echo ok && bash <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "echo \"$(bash <<'EOF'\nsend\"\"-mail --to alice\nEOF\n)\"",
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }

  const safe = [
    "cat <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "cat <<< 'send\"\"-mail --to alice'",
    "echo bash <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "sh -c 'echo ok' <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash -c 'echo ok' <<< 'send\"\"-mail --to alice'",
    "sh script.sh <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash -s +s script.sh <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash 3<<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash 3<<< 'send\"\"-mail --to alice'",
    "bash <<'EOF'\necho ok\nEOF",
  ]
  for (const cmd of safe) {
    assert.equal(matchShellGate(cmd, gates), undefined, `unexpected gate hit for: ${cmd}`)
  }
})
