// Persona runtime for pi (docs/integrations/pi.md): a pi extension that puts the sessions of this pi process — a terminal, an RPC
// host, or pi-web's server — into the Persona apps through the personad node on this machine
// (~/.persona/runtime.sock, docs/integrations/runtimes.md). It does nothing visible until a node listens.
//
// Configuration (optional): <agent dir>/persona.json — { "approve": ["bash"], "askUser": true, "answerFirst": "auto",
// "autoUpdate": true, "providers": true }.
//
// Model providers (docs/integrations/pi.md "Persona's model providers"): Persona's providers this computer is in scope for
// are registered in pi (keys in memory only), so a computer without a models.json can still run pi; the user's own
// configuration wins.
//
// Updates (docs/integrations/pi.md "Automatic updates"): installed from a store (pi's settings name <store>/current/pi), this extension takes
// the version the node carries — installs it as current and, once its sessions are idle, has each of them reload
// (pi reads extensions afresh on reload), so the new code runs in this same process. Installed from anywhere else (a
// checkout), it never updates itself.

import { SessionManager } from '@earendil-works/pi-coding-agent'
import { Type } from 'typebox'
import { envValue } from '../runtime-sdk/lib/identity.js'
import { selfPackage } from '../runtime-sdk/index.js'
import { piHostOptions, piOneShot, readPiConfig, sharedPiGlobals } from './lib/compat.js'
import { createPiHost, herdrPaneOf, piWebOf } from './lib/pi.js'
import { usePersonaProviders } from './lib/providers.js'

const SELF = selfPackage(import.meta.url, 'persona-pi-runtime')

// One host per process and version: pi loads this module once and calls the factory once per session; a reload
// that brings a new version loads it again, and that version's host takes the process over from the one before.
function host() {
  sharedPiGlobals()
  const slot = (globalThis.__personaPi ??= {})
  if (slot.host && slot.hash === SELF.hash) {
    if (slot.host.retired) slot.host.revive() // a switch that brought this same version back
    return slot.host
  }
  slot.host?.stop() // an older version's: its sessions are reloading onto this one
  if (globalThis.__personaPiHost) { // the host of a version from before self-update
    try {
      globalThis.__personaPiHost.stop()
    } catch {}
    globalThis.__personaPiHost = undefined
  }
  const c = readPiConfig()
  const { askUser, ...hostOptions } = piHostOptions(c)
  const web = piWebOf()
  slot.hash = SELF.hash
  slot.host = createPiHost({
    SessionManager,
    web,
    // A pi in a herdr pane: the node shows it as herdr's session (pi-web's server may run in a pane too: not it); a
    // pane of a named herdr session comes with the session (herdrPaneOf).
    paneId: web ? undefined : herdrPaneOf(process.env),
    log: (m) => { if (envValue('PERSONA_PI_DEBUG')) console.error(m) },
  }, {
    ...hostOptions,
    // The same process to the node across versions: the next version's host replaces this connection.
    instance: `pi-${process.pid}`,
    update: SELF.store && c.autoUpdate !== false ? { name: SELF.name, hash: SELF.hash, store: SELF.store } : undefined,
  })
  globalThis.__personaPiAskUser = askUser
  return slot.host
}

export default async function persona(pi) {
  // Before anything else, one-shot runs too: they need a model as much as a session does.
  if (readPiConfig().providers !== false) {
    await usePersonaProviders(pi, { log: (m) => { if (envValue('PERSONA_PI_DEBUG')) console.error(m) } })
  }
  // Not for one-shot runs (pi -p, --print, --mode json): nothing to drive from the phone, outside pi-web's server.
  if (!piWebOf() && piOneShot(process.argv)) return
  host().register(pi, { Type: globalThis.__personaPiAskUser ? Type : undefined, A2AType: Type })
}
