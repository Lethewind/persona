// Mandatory Assistant shell gates.
// Match declared command names and script paths.
export function shellWordsRe(words) {
  const esc = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  const alts = (Array.isArray(words) ? words : [])
    .filter((w) => typeof w === 'string' && w !== '')
    .map((w) => (w.includes('/') ? `[^\\s;&|()\`"'<>]*${esc(w)}` : `(?:[^\\s;&|()\`"'<>]*/)?${esc(w)}`))
  return alts.length ? new RegExp(`(^|[\\s;&|(\`$"'><])(${alts.join('|')})([\\s;&|)\`"'<>]|$)`) : null
}

const SHELL_BINARIES = new Set(['sh', 'bash', 'zsh', 'dash', 'ksh', 'ash'])

const ANSI_C_ESCAPES = { a: '\x07', b: '\b', e: '\x1b', E: '\x1b', f: '\f', n: '\n', r: '\r', t: '\t', v: '\v', '\\': '\\', "'": "'", '"': '"', '?': '?' }

function skipLineCont(s, i) {
  while (s[i] === '\\' && s[i + 1] === '\n') i += 2
  return i
}

function readAnsiC(command, start) {
  const n = command.length
  let i = start
  let text = ''
  while (i < n && command[i] !== "'") {
    if (command[i] === '\\' && i + 1 < n) {
      const next = command[i + 1]
      if (next === 'x') {
        const hex = /^[0-9a-fA-F]{1,2}/.exec(command.slice(i + 2))
        if (hex) {
          text += String.fromCharCode(parseInt(hex[0], 16))
          i += 2 + hex[0].length
          continue
        }
      }
      const oct = /^[0-7]{1,3}/.exec(command.slice(i + 1))
      if (oct) {
        text += String.fromCharCode(parseInt(oct[0], 8))
        i += 1 + oct[0].length
        continue
      }
      if (next === 'u' || next === 'U') {
        const uni = (next === 'u' ? /^[0-9a-fA-F]{1,4}/ : /^[0-9a-fA-F]{1,8}/).exec(command.slice(i + 2))
        if (uni) {
          const cp = parseInt(uni[0], 16)
          if (cp <= 0x10ffff) text += String.fromCodePoint(cp)
          i += 2 + uni[0].length
          continue
        }
      }
      text += ANSI_C_ESCAPES[next] ?? next
      i += 2
      continue
    }
    text += command[i++]
  }
  if (i < n) i++
  return { text, end: i }
}

function scanHeredocBody(body, embedded) {
  const n = body.length
  let i = 0
  while (i < n) {
    if (body[i] === '\\' && i + 1 < n) {
      i += 2
      continue
    }
    if (body[i] === '$') {
      const next = skipLineCont(body, i + 1)
      if (body[next] === '(') {
        const sub = readCommandSub(body, next + 1)
        embedded.push(sub.body)
        i = sub.end
        continue
      }
    }
    if (body[i] === '`') {
      const sub = readBacktick(body, i + 1, false)
      embedded.push(sub.body)
      i = sub.end
      continue
    }
    i++
  }
}

function consumeHeredocs(command, start, heredocs, embedded) {
  const n = command.length
  let i = start
  for (const hd of heredocs) {
    const bodyStart = i
    let bodyEnd = n
    while (i < n) {
      const nl = command.indexOf('\n', i)
      const lineEnd = nl >= 0 ? nl : n
      let line = command.slice(i, lineEnd)
      if (hd.stripTabs) line = line.replace(/^\t+/, '')
      if (line === hd.delim) {
        bodyEnd = i
        i = nl >= 0 ? nl + 1 : n
        break
      }
      i = nl >= 0 ? nl + 1 : n
    }
    const body = command.slice(bodyStart, bodyEnd)
    if (hd.target) hd.target.push(body)
    if (!hd.quoted && embedded) scanHeredocBody(body, embedded)
  }
  heredocs.length = 0
  return i
}

function readCommandSub(command, start) {
  const n = command.length
  let i = start
  let depth = 1
  let cmdPos = true
  let word = ''
  let hasWord = false
  let wordQuoted = false
  let expectHeredoc = false
  let heredocStrip = false
  const heredocs = []
  const caseStack = []
  const finishWord = () => {
    if (!hasWord) return
    if (expectHeredoc) {
      heredocs.push({ delim: word, stripTabs: heredocStrip, quoted: wordQuoted })
      expectHeredoc = false
    } else {
      const top = caseStack.at(-1)
      if (top && top.depth === depth) {
        if (top.stage === 'word') {
          top.stage = 'in'
        } else if (top.stage === 'in' && !wordQuoted && word === 'in') {
          top.stage = 'pattern'
        } else if ((top.stage === 'pattern' || (top.stage === 'body' && cmdPos)) && !wordQuoted && word === 'esac') {
          caseStack.pop()
          cmdPos = false
        } else if (top.stage === 'body') {
          if (cmdPos && !wordQuoted && word === 'case') caseStack.push({ depth, stage: 'word' })
          cmdPos = !wordQuoted && (word === 'then' || word === 'do' || word === 'else' || word === 'elif' || word === '!' || word === '{')
        }
      } else {
        if (cmdPos && !wordQuoted && word === 'case') caseStack.push({ depth, stage: 'word' })
        cmdPos = !wordQuoted && (word === 'then' || word === 'do' || word === 'else' || word === 'elif' || word === '!' || word === '{')
      }
    }
    word = ''
    hasWord = false
    wordQuoted = false
  }
  while (i < n && depth > 0) {
    const ch = command[i]
    if (ch === '#' && !hasWord) {
      while (i < n && command[i] !== '\n') i++
      continue
    }
    if (ch === '\n') {
      finishWord()
      expectHeredoc = false
      cmdPos = true
      i++
      if (heredocs.length) i = consumeHeredocs(command, i, heredocs, null)
      continue
    }
    if (/\s/.test(ch)) {
      finishWord()
      i++
      continue
    }
    if (ch === '<' && command[i + 1] !== '(') {
      finishWord()
      if (command.startsWith('<<-', i)) {
        expectHeredoc = true
        heredocStrip = true
        i += 3
      } else if (command.startsWith('<<<', i)) {
        i += 3
      } else if (command[i + 1] === '<') {
        expectHeredoc = true
        heredocStrip = false
        i += 2
      } else {
        i += (command[i + 1] === '&' || command[i + 1] === '>') ? 2 : 1
      }
      continue
    }
    if (ch === '>' && command[i + 1] !== '(') {
      finishWord()
      i += (command[i + 1] === '>' || command[i + 1] === '&' || command[i + 1] === '|') ? 2 : 1
      continue
    }
    if (ch === ';' || ch === '&' || ch === '|') {
      finishWord()
      expectHeredoc = false
      const top = caseStack.at(-1)
      if (ch === ';' && (command[i + 1] === ';' || command[i + 1] === '&')) {
        if (top && top.depth === depth && top.stage === 'body') top.stage = 'pattern'
        i += command.startsWith(';;&', i) ? 3 : 2
      } else {
        i++
      }
      cmdPos = true
      continue
    }
    if (ch === '(') {
      finishWord()
      const top = caseStack.at(-1)
      if (!(top && top.depth === depth && top.stage === 'pattern')) {
        depth++
        cmdPos = true
      }
      i++
      continue
    }
    if (ch === ')') {
      finishWord()
      const top = caseStack.at(-1)
      if (top && top.depth === depth && top.stage === 'pattern') {
        top.stage = 'body'
        cmdPos = true
        i++
        continue
      }
      depth--
      if (depth === 0) return { body: command.slice(start, i), end: i + 1 }
      i++
      continue
    }
    if (ch === '\\' && i + 1 < n) {
      if (command[i + 1] === '\n') {
        i += 2
        continue
      }
      hasWord = true
      wordQuoted = true
      word += command[i + 1]
      i += 2
      continue
    }
    if (ch === '$') {
      const next = skipLineCont(command, i + 1)
      if (command[next] === "'") {
        hasWord = true
        wordQuoted = true
        const ansi = readAnsiC(command, next + 1)
        word += ansi.text
        i = ansi.end
        continue
      }
      if (command[next] === '(') {
        hasWord = true
        i = readCommandSub(command, next + 1).end
        continue
      }
      if (command[next] === '"') {
        hasWord = true
        wordQuoted = true
        const dq = readDoubleQuoted(command, next + 1, null)
        word += dq.text
        i = dq.end
        continue
      }
    }
    if (ch === "'") {
      hasWord = true
      wordQuoted = true
      i++
      while (i < n && command[i] !== "'") word += command[i++]
      if (i < n) i++
      continue
    }
    if (ch === '"') {
      hasWord = true
      wordQuoted = true
      const dq = readDoubleQuoted(command, i + 1, null)
      word += dq.text
      i = dq.end
      continue
    }
    if (ch === '`') {
      hasWord = true
      i++
      while (i < n && command[i] !== '`') i += command[i] === '\\' && i + 1 < n ? 2 : 1
      if (i < n) i++
      continue
    }
    hasWord = true
    word += ch
    i++
  }
  return { body: command.slice(start, i), end: i }
}

function readBacktick(command, start, inDoubleQuotes) {
  const n = command.length
  let i = start
  let body = ''
  while (i < n && command[i] !== '`') {
    if (command[i] === '\\' && i + 1 < n) {
      const next = command[i + 1]
      if (next === '\n') {
        i += 2
        continue
      }
      body += (next === '$' || next === '`' || next === '\\' || (inDoubleQuotes && next === '"')) ? next : `\\${next}`
      i += 2
      continue
    }
    body += command[i++]
  }
  if (i < n) i++
  return { body, end: i }
}

function readParamSub(command, start, embedded) {
  const n = command.length
  let i = start
  let text = '${'
  while (i < n && command[i] !== '}') {
    if (command[i] === '\\' && i + 1 < n) {
      const next = command[i + 1]
      if (next === '\n') {
        i += 2
        continue
      }
      text += `\\${next}`
      i += 2
      continue
    }
    if (command[i] === '"') {
      const dq = readDoubleQuoted(command, i + 1, embedded)
      text += `"${dq.text}"`
      i = dq.end
      continue
    }
    if (command[i] === '$') {
      const next = skipLineCont(command, i + 1)
      if (command[next] === '(') {
        const sub = readCommandSub(command, next + 1)
        embedded?.push(sub.body)
        i = sub.end
        continue
      }
      if (command[next] === '{') {
        const sub = readParamSub(command, next + 1, embedded)
        text += sub.text
        i = sub.end
        continue
      }
      if (command[next] === '"') {
        const dq = readDoubleQuoted(command, next + 1, embedded)
        text += `$"${dq.text}"`
        i = dq.end
        continue
      }
    }
    if (command[i] === '`') {
      const sub = readBacktick(command, i + 1, true)
      embedded?.push(sub.body)
      i = sub.end
      continue
    }
    text += command[i++]
  }
  if (i < n) {
    text += '}'
    i++
  }
  return { text, end: i }
}

function readDoubleQuoted(command, start, embedded) {
  const n = command.length
  let i = start
  let text = ''
  while (i < n && command[i] !== '"') {
    if (command[i] === '\\' && i + 1 < n) {
      const next = command[i + 1]
      if (next === '\n') {
        i += 2
        continue
      }
      text += (next === '"' || next === '\\' || next === '$' || next === '`') ? next : `\\${next}`
      i += 2
      continue
    }
    if (command[i] === '$') {
      const next = skipLineCont(command, i + 1)
      if (command[next] === '(') {
        const sub = readCommandSub(command, next + 1)
        embedded?.push(sub.body)
        i = sub.end
        continue
      }
      if (command[next] === '{') {
        const sub = readParamSub(command, next + 1, embedded)
        text += sub.text
        i = sub.end
        continue
      }
    }
    if (command[i] === '`') {
      const sub = readBacktick(command, i + 1, true)
      embedded?.push(sub.body)
      i = sub.end
      continue
    }
    text += command[i++]
  }
  if (i < n) i++
  return { text, end: i }
}

// Parse shell words/operators, split simple commands, and retain nested substitutions.
function tokenizeShell(command) {
  const tokens = []
  const commands = []
  const embedded = []
  let cmd = { args: [], stdins: [] }
  let cur = ''
  let hasToken = false
  let quoted = false
  let redirTarget = false
  let redirWord = false
  let expectHeredoc = false
  let expectHereString = false
  let heredocStrip = false
  let heredocStdin = false
  const heredocs = []
  let i = 0
  const n = command.length
  const endCommand = () => {
    if (cmd.args.length || cmd.stdins.length) {
      commands.push(cmd)
      cmd = { args: [], stdins: [] }
    }
  }
  const flush = (asRedir = false) => {
    if (hasToken) {
      if (expectHeredoc) {
        heredocs.push({ delim: cur, stripTabs: heredocStrip, quoted, target: heredocStdin ? cmd.stdins : null })
        expectHeredoc = false
        heredocStdin = false
      } else if (expectHereString) {
        if (heredocStdin) cmd.stdins.push(cur)
        expectHereString = false
        heredocStdin = false
      }
      tokens.push(cur)
      if (!asRedir && !redirTarget) cmd.args.push(cur)
      if (redirTarget) redirTarget = false
      cur = ''
      hasToken = false
      quoted = false
      redirWord = false
    } else if (redirTarget && redirWord) {
      redirTarget = false
      redirWord = false
      expectHereString = false
      heredocStdin = false
    }
  }
  while (i < n) {
    const ch = command[i]
    if (ch === '#' && !hasToken) {
      while (i < n && command[i] !== '\n') i++
      continue
    }
    if ((ch === '<' || ch === '>') && command[i + 1] === '(') {
      const sub = readCommandSub(command, i + 2)
      embedded.push(sub.body)
      hasToken = true
      cur += `${ch}()`
      i = sub.end
      continue
    }
    if (ch === '<' || ch === '>') {
      const isFd = hasToken && !quoted && (/^\d+$/.test(cur) || /^\{[A-Za-z_][A-Za-z0-9_]*\}$/.test(cur))
      const stdinFd = !isFd || cur === '0'
      flush(isFd)
      if (ch === '<') {
        if (command.startsWith('<<-', i)) {
          expectHeredoc = true
          heredocStrip = true
          heredocStdin = stdinFd
          i += 3
        } else if (command.startsWith('<<<', i)) {
          expectHereString = true
          heredocStdin = stdinFd
          i += 3
        } else if (command[i + 1] === '<') {
          expectHeredoc = true
          heredocStrip = false
          heredocStdin = stdinFd
          i += 2
        } else if (command[i + 1] === '&' || command[i + 1] === '>') {
          i += 2
        } else {
          i++
        }
      } else {
        if (command[i + 1] === '>' || command[i + 1] === '&' || command[i + 1] === '|') i += 2
        else i++
      }
      redirTarget = true
      redirWord = false
      continue
    }
    if (ch === '&' && command[i + 1] === '>') {
      flush()
      i += command[i + 2] === '>' ? 3 : 2
      redirTarget = true
      redirWord = false
      continue
    }
    if (ch === '\n') {
      flush()
      redirTarget = false
      redirWord = false
      expectHeredoc = false
      expectHereString = false
      heredocStdin = false
      endCommand()
      i++
      if (heredocs.length) i = consumeHeredocs(command, i, heredocs, embedded)
      continue
    }
    if (/[;|&()]/.test(ch)) {
      flush()
      redirTarget = false
      redirWord = false
      expectHeredoc = false
      expectHereString = false
      heredocStdin = false
      endCommand()
      i++
      continue
    }
    if (/\s/.test(ch)) {
      flush()
      i++
      continue
    }
    if (ch === '`') {
      const sub = readBacktick(command, i + 1, false)
      embedded.push(sub.body)
      if (redirTarget) redirWord = true
      i = sub.end
      continue
    }
    if (ch === '$') {
      const next = skipLineCont(command, i + 1)
      if (command[next] === '(') {
        const sub = readCommandSub(command, next + 1)
        embedded.push(sub.body)
        if (redirTarget) redirWord = true
        i = sub.end
        continue
      }
      if (command[next] === "'") {
        hasToken = true
        quoted = true
        const ansi = readAnsiC(command, next + 1)
        cur += ansi.text
        i = ansi.end
        continue
      }
      if (command[next] === '"') {
        hasToken = true
        quoted = true
        const dq = readDoubleQuoted(command, next + 1, embedded)
        cur += dq.text
        i = dq.end
        continue
      }
    }
    if (ch === "'") {
      hasToken = true
      quoted = true
      i++
      while (i < n && command[i] !== "'") {
        cur += command[i++]
      }
      if (i < n) i++
      continue
    }
    if (ch === '"') {
      hasToken = true
      quoted = true
      const dq = readDoubleQuoted(command, i + 1, embedded)
      cur += dq.text
      i = dq.end
      continue
    }
    if (ch === '\\' && i + 1 < n) {
      if (command[i + 1] === '\n') {
        i += 2
        continue
      }
      hasToken = true
      quoted = true
      cur += command[i + 1]
      i += 2
      continue
    }
    hasToken = true
    cur += ch
    i++
  }
  flush()
  endCommand()
  return { tokens, commands, embedded }
}

function tokenMatchesWord(token, word) {
  if (!token || !word) return false
  const normTok = token.replace(/\\/g, '/')
  const normWord = word.replace(/\\/g, '/')
  if (normTok === normWord) return true
  return normTok.endsWith(`/${normWord}`)
}

function basenameOf(token) {
  const norm = token.replace(/\\/g, '/')
  const idx = norm.lastIndexOf('/')
  return idx >= 0 ? norm.slice(idx + 1) : norm
}

// Build command gates from the current tool inventory.
export function extractShellGates(tools) {
  const out = []
  for (const t of Array.isArray(tools) ? tools : []) {
    if (!Array.isArray(t?.shell) || t.shell.length === 0) continue
    const words = t.shell.filter((w) => typeof w === 'string' && w !== '')
    const re = shellWordsRe(words)
    if (re) out.push({ name: t.name, command: words[0], words, re })
  }
  return out
}

const EXEC_PREFIX = new Set(['env', 'command', 'exec', 'nohup', 'nice', 'time', 'timeout', 'sudo', '!', '{', 'then', 'do', 'else', 'elif'])
const PREFIX_ARG_FLAGS = {
  env: new Set(['-u', '-C', '-S', '--unset', '--chdir']),
  exec: new Set(['-a']),
  nice: new Set(['-n']),
  timeout: new Set(['-s', '-k']),
  sudo: new Set(['-u', '-g', '-C', '-h', '-p', '-t']),
}

function isShellPrefix(args, end) {
  for (let k = 0; k < end; k++) {
    const tok = args[k]
    if (/^[A-Za-z_][A-Za-z0-9_]*=/.test(tok)) continue
    const w = basenameOf(tok)
    if (!EXEC_PREFIX.has(w)) return false
    const takeArg = PREFIX_ARG_FLAGS[w]
    while (k + 1 < end && args[k + 1].startsWith('-')) {
      const flag = args[++k]
      if (flag === '--') break
      if (takeArg?.has(flag) && k + 1 < end) k++
    }
    if (w === 'timeout' && k + 1 < end) k++
  }
  return true
}

function shellCommandArgs(tokens, start, base) {
  const isZsh = base === 'zsh'
  const isKsh = base === 'ksh'
  const shortRe = isZsh ? /^[-+][A-Za-z0-9][A-Za-z0-9_-]*$/ : /^[-+][A-Za-z][A-Za-z0-9_-]*$/
  const out = []
  let readsStdin = false
  const scan = (j, hasC, hasS, mode) => {
    for (; j < tokens.length; j++) {
      const arg = tokens[j]
      if (arg === '+') continue
      if (arg === '--' || arg === '-') {
        if (hasC) {
          if (j + 1 < tokens.length) out.push(tokens[j + 1])
        } else if (hasS || j + 1 >= tokens.length) {
          readsStdin = true
        } else if (isKsh) {
          out.push(tokens[j + 1])
        }
        return
      }
      if (arg.startsWith('--') && arg.length > 2) {
        if (arg === '--rcfile' || arg === '--init-file' || (isZsh && arg === '--emulate')) j++
        continue
      }
      if (shortRe.test(arg)) {
        const isDash = arg[0] === '-'
        if (isZsh) {
          for (let k = 1; k < arg.length; k++) {
            const ch = arg[k]
            if (ch === 'o') {
              if (k === arg.length - 1) j++
              break
            }
            if (isDash && ch === 'c') hasC = true
            if (ch === 's') hasS = isDash
          }
          continue
        }
        if (isKsh) {
          for (let k = 1; k < arg.length; k++) {
            const ch = arg[k]
            if (ch === 'o') {
              if (k === arg.length - 1) {
                const next = tokens[j + 1]
                if (next === '-' || (next && next[0] !== '-' && next[0] !== '+')) j++
              }
              break
            }
            if (ch === 'R') {
              if (k === arg.length - 1) j++
              break
            }
            if (isDash && ch === 'c') hasC = true
            if (ch === 's') hasS = isDash
          }
          continue
        }
        let oIdx = -1
        for (let k = 1; k < arg.length; k++) {
          if (arg[k] === 'o' || arg[k] === 'O') {
            oIdx = k
            break
          }
        }
        const pureLetters = /^[-+][A-Za-z]+$/.test(arg)
        if (oIdx >= 0 && oIdx < arg.length - 1 && mode === 'auto') {
          if (pureLetters) scan(j, hasC, hasS, 'cluster')
          scan(j, hasC, hasS, 'attached')
          return
        }
        if (mode === 'attached' || !pureLetters) {
          for (let k = 1; k < arg.length; k++) {
            const ch = arg[k]
            if (ch === 'o' || ch === 'O') {
              if (k === arg.length - 1) j++
              break
            }
            if (isDash && ch === 'c') hasC = true
            if (ch === 's') hasS = isDash
          }
          continue
        }
        let extra = 0
        for (let k = 1; k < arg.length; k++) {
          const ch = arg[k]
          if (ch === 'o' || ch === 'O') {
            extra++
          } else if (isDash && ch === 'c') {
            hasC = true
          } else if (ch === 's') {
            hasS = isDash
          }
        }
        j += extra
        continue
      }
      if (hasC) out.push(arg)
      else if (hasS) readsStdin = true
      else if (isKsh) out.push(arg)
      return
    }
    if (!hasC) readsStdin = true
  }
  scan(start, false, false, 'auto')
  return { inline: out, readsStdin }
}

// Find a gate hit, including nested commands.
export function matchShellGate(command, gates, depth = 0) {
  if (depth > 4 || typeof command !== 'string' || !command.trim() || !Array.isArray(gates) || gates.length === 0) {
    return undefined
  }
  const { tokens, commands, embedded } = tokenizeShell(command)
  for (const tok of tokens) {
    for (const g of gates) {
      const words = Array.isArray(g.words) ? g.words : (g.command ? [g.command] : [])
      if (words.some((w) => tokenMatchesWord(tok, w))) return g
    }
  }
  // Check eval, nested shells and substitutions.
  for (const { args: cmdArgs, stdins } of commands) {
    for (let i = 0; i < cmdArgs.length; i++) {
      const base = basenameOf(cmdArgs[i])
      if (base === 'eval' && i + 1 < cmdArgs.length) {
        const sub = matchShellGate(cmdArgs.slice(i + 1).join(' '), gates, depth + 1)
        if (sub) return sub
      } else if (SHELL_BINARIES.has(base)) {
        const { inline, readsStdin } = shellCommandArgs(cmdArgs, i + 1, base)
        for (const inner of inline) {
          const sub = matchShellGate(inner, gates, depth + 1)
          if (sub) return sub
        }
        if (readsStdin && stdins.length && isShellPrefix(cmdArgs, i)) {
          for (const inner of stdins) {
            const sub = matchShellGate(inner, gates, depth + 1)
            if (sub) return sub
          }
        }
      }
    }
  }
  for (const inner of embedded) {
    const sub = matchShellGate(inner, gates, depth + 1)
    if (sub) return sub
  }
  return gates.find((g) => g.re?.test(command))
}
