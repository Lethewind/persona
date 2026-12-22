import { decisionRelayEchoId } from '../core/FeedTailProtocol';
import { Wire } from './Wire';
import { domainDetailRow } from './TaskRouteCompat';
import type { ClientModel } from './ClientModel';
import type { HubRepository } from './HubRepository';

export type BriefAction = 'accept' | 'complete' | 'handled';

export function briefOutcomeTextKey(outcome: string): string {
  switch (outcome) {
    case 'recorded_pending': return 'card_action_recorded_pending';
    case 'recorded_blocked': return 'w42b2_recorded_refused_short';
    case 'recorded_supervisor': return 'card_action_recorded_supervisor';
    case 'sent': return 'chat_side_request_sent_note';
    default: return 'brief_row_' + outcome;
  }
}

export function briefTake(row: Record<string,Object>): string {
  const outcome = Wire.text(row,'outcome').trim();
  if (outcome === 'decide') return Wire.text(row,'recommend').trim() ? 'recommendation' : '';
  return outcome ? 'got_it' : 'accept';
}

export function briefWritable(value: Record<string,Object>): boolean {
  return !Wire.bool(value,'read_only',Wire.bool(value,'readonly')) &&
    (!Wire.has(value,'can_write') || Wire.bool(value,'can_write'));
}

function rowKey(scope: string, section: string, row: Record<string,Object>): string {
  return JSON.stringify([scope,section,Wire.text(row,'id'),section==='accept' ? Wire.text(row,'asked_at') : '']);
}

export interface BriefRoute {
  scope: string;
  manager: string;
  loadRepository: () => Promise<HubRepository>;
  current: () => boolean;
  blocked: (path: string) => boolean;
  reloadTodos: () => Promise<void>;
}

export function briefRowPath(manager: string, id: string, action: BriefAction): string {
  if (action === 'handled') {
    const suffix = '/handled';
    return '/api/v1/later/' + encodeURIComponent(id) + suffix + (manager ? '?manager=' + encodeURIComponent(manager) : '');
  }
  // Domain cutover (#34745 H1): both accept and the completion detail/read and PATCH address the
  // canonical Core Task twin. The repository's strict pre-handler fallback retries the legacy
  // /todos pattern once on an N-1 Hub. Completion decodes {task}; the round check reads ask.asked_at.
  const suffix = action === 'accept' ? '/accept' : '';
  return '/api/v1/tasks/' + encodeURIComponent(id) + suffix + (manager ? '?manager=' + encodeURIComponent(manager) : '');
}

function replacing(entries: Record<string,string>, key: string, value: string): Record<string,string> {
  const next: Record<string,string> = {};
  Object.keys(entries).forEach((other: string) => { if (other!==key) next[other]=entries[other]; });
  if (value) next[key]=value;
  return next;
}

@ObservedV2
export class BriefRowLedger {
  @Trace private outcomes: Record<string,string> = {};
  @Trace private errors: Record<string,string> = {};
  @Trace private details: Record<string,string> = {};

  outcome(scope: string, section: string, row: Record<string,Object>): string {
    return this.outcomes[rowKey(scope,section,row)] || '';
  }
  error(scope: string, section: string, row: Record<string,Object>): string {
    return this.errors[rowKey(scope,section,row)] || '';
  }

  detail(scope: string, section: string, row: Record<string,Object>): string {
    return this.details[rowKey(scope,section,row)] || '';
  }

  /** A closed briefing row is not proof of delivery; never erase a more precise receipt with it. */
  noteHandled(scope: string, row: Record<string,Object>): void {
    const key=rowKey(scope,'accept',row);
    if (!this.outcomes[key] && Wire.bool(row,'handled')) this.outcomes=replacing(this.outcomes,key,'already');
  }

  reconcileBlocked(scope: string, row: Record<string,Object>, todo: Record<string,Object>): boolean {
    const ask=Wire.object(todo,'ask'), round=Wire.text(row,'asked_at');
    if (!round || Wire.text(todo,'id')!==Wire.text(row,'id') || Wire.text(ask,'asked_at')!==round ||
        Wire.text(ask,'delivery')!=='blocked' || !Wire.text(ask,'chosen').trim()) return false;
    const key=rowKey(scope,'accept',row);
    if (!['busy','sent','recorded_blocked'].includes(this.outcomes[key])) {
      this.outcomes=replacing(this.outcomes,key,'recorded_blocked');
      this.errors=replacing(this.errors,key,''); this.details=replacing(this.details,key,'');
    }
    return true;
  }

  waitingForDelivery(scope: string, row: Record<string,Object>): boolean {
    return ['recorded_pending','recorded_blocked'].includes(this.outcome(scope,'accept',row));
  }

  /** Only a node's exact user-input echo can bind a routed recommendation (which has no round) to this accept. */
  async reconcileEcho(scope: string, row: Record<string,Object>, todo: Record<string,Object>, items: Record<string,Object>[],
    readItems: (machine: string, session: string) => Promise<Record<string,Object>>, current: () => boolean): Promise<void> {
    const id=Wire.text(row,'id'), round=Wire.text(row,'asked_at'), choice=Wire.text(row,'recommend'), origin=Wire.text(todo,'origin');
    if (!choice || !origin || !round || Wire.text(todo,'id')!==id) return;
    const agents=Wire.rows(todo,'agents');
    for (const item of items) {
      if (Wire.text(item,'kind')!=='routed' || Wire.text(item,'ref')!==id || Wire.text(item,'conversation')!==origin) continue;
      const body=Wire.object(item,'body'), text=Wire.text(body,'text'), machine=Wire.text(body,'machine_id'), session=Wire.text(body,'session_id');
      if (!text || !machine || !session || Wire.text(body,'relay')!=='answer' || Wire.text(body,'answer')!==choice ||
          !agents.some((a: Record<string,Object>) => Wire.text(a,'machine_id')===machine && Wire.text(a,'session_id')===session &&
            !a['released_at'] && !a['dismissed_at'] && !a['start_error'])) continue;
      if (!current() || !this.waitingForDelivery(scope,row)) return;
      const page=await readItems(machine,session);
      if (!current() || !this.waitingForDelivery(scope,row)) return;
      if (!Wire.bool(page,'strict_read') || Wire.bool(page,'partial') || Wire.bool(page,'fallback')) continue;
      const msgID=decisionRelayEchoId(id,round,session,text);
      if (Wire.rows(page,'items').some((entry: Record<string,Object>) => {
        const source=Wire.object(entry,'source');
        return Wire.text(entry,'role')==='user' && Wire.text(entry,'kind')==='text' && !entry['withdrawn'] &&
          Wire.text(entry,'client_msg_id')===msgID && Wire.text(source,'kind')==='conversation' && Wire.text(source,'conversation_id')===origin;
      })) {
        const key=rowKey(scope,'accept',row);
        this.outcomes=replacing(this.outcomes,key,'sent'); this.errors=replacing(this.errors,key,''); this.details=replacing(this.details,key,'');
        return;
      }
    }
  }

  async perform(route: BriefRoute, section: string, row: Record<string,Object>, action: BriefAction): Promise<boolean> {
    const id = Wire.text(row,'id'), round = Wire.text(row,'asked_at'), take = briefTake(row);
    const offered = action === 'handled' ? section === 'later' : section === 'accept' && !!round.trim() &&
      (action === 'accept' ? !!take : Wire.text(row,'outcome').trim() === 'decide');
    if (!id || !offered || !route.current()) return false;
    const key = rowKey(route.scope,section,row), path = briefRowPath(route.manager,id,action);
    if (this.outcomes[key] || route.blocked(path)) return false;
    this.outcomes=replacing(this.outcomes,key,'busy');
    this.errors=replacing(this.errors,key,'');
    this.details=replacing(this.details,key,'');
    let outcome = '', error = '', detail = '', refresh = false;
    try {
      const repository=await route.loadRepository();
      if (!route.current() || route.blocked(path)) return false;
      if (action === 'complete') {
        // The completion PATCH has no round parameter. Re-read the actual decision before ending it.
        // The canonical /tasks detail answers {task} (rich detail row incl. ask.asked_at); the
        // repository's strict fallback may answer the legacy {todo}.
        const live = domainDetailRow(await repository.call(path,'GET',{},'',route.current)) || {};
        if (!route.current()) return false;
        if (Wire.text(live,'id')!==id || Wire.text(live,'manager',route.manager)!==route.manager) {
          error='request_updated'; return false;
        }
        if (!briefWritable(live)) { error='permission_denied'; return false; }
        const ask=Wire.object(live,'ask');
        if (Wire.text(live,'done_at') || Wire.bool(live,'done') || Wire.text(ask,'asked_at')!==round || Wire.text(ask,'outcome').trim()!=='decide') {
          outcome='already'; return false;
        }
      }
      const accepted = (result: Record<string,Object>): boolean => {
        if (action!=='complete') return Wire.bool(result,'ok');
        // /tasks PATCH answers the narrow {task: TaskWritten}; the legacy twin answers {todo}.
        const row = domainDetailRow(result) || {};
        return Wire.text(row,'id')===id && Wire.text(row,'manager',route.manager)===route.manager &&
          (!!Wire.text(row,'done_at') || Wire.bool(row,'done'));
      };
      const body=action==='complete' ? Wire.payload(['done'],[true]) :
        action==='accept' ? Wire.payload(['asked_at'],[round]) : Wire.payload([],[]);
      const response=await repository.call(path,action==='complete'?'PATCH':'POST',body,'',route.current,false,accepted,action==='handled');
      if (!accepted(response)) { outcome='unknown'; return false; }
      if (action==='accept' && Wire.text(response,'delivered')==='pending') outcome='recorded_pending';
      else if (action==='accept' && Wire.text(response,'delivered')==='none') { outcome='recorded_supervisor'; detail=Wire.text(response,'reason').trim(); }
      else outcome=action==='handled'?'handled':action==='complete'?'completed':take==='accept'?'accepted':take==='got_it'?'noted':'recommended';
      refresh = action!=='handled';
      return true;
    } catch (cause) {
      const failure=cause as Object as Record<string,Object>, status=Wire.number(failure,'status'), fields=Wire.object(failure,'fields');
      if (Wire.bool(failure,'resultPending')) outcome='pending';
      else if (Wire.bool(failure,'resultUnknown') || Wire.text(failure,'code')==='send_in_doubt') outcome='unknown';
      else if (action==='accept' && status===422 && Wire.text(failure,'code')==='todo_accept_delivery_changed') { outcome='recheck_waiting'; refresh=true; }
      else if (action==='accept' && status===423 && Wire.bool(fields,'recorded') && Wire.text(fields,'delivered')==='none') outcome='recorded_blocked';
      else if (action!=='complete' && status===409) outcome='already';
      else if (action!=='complete' && status===404) outcome='unsupported';
      else if (status===401 || status===403) error='permission_denied';
      else if (Wire.text(failure,'code')==='request_updated' || Wire.text(failure,'message')==='request_updated') error='request_updated';
      else error=action==='handled'?'brief_row_handle_failed':action==='complete'?'brief_row_complete_failed':'brief_row_accept_failed';
      if (error || outcome==='unknown' || outcome==='recorded_blocked') detail=Wire.text(failure,'userMessage').trim().slice(0,512);
      return false;
    } finally {
      // This key names the original account and round even if navigation changed while the Hub was responding.
      this.outcomes=replacing(this.outcomes,key,outcome);
      this.errors=replacing(this.errors,key,error);
      this.details=replacing(this.details,key,detail);
      // Publish the receipt before refreshing: an immediate blocked/sent observation must win.
      if (refresh && route.current()) {
        try { await route.reloadTodos(); } catch (_) { /* Keep the write's receipt if the read fails. */ }
      }
    }
  }
}

const ledgers: WeakMap<ClientModel,BriefRowLedger> = new WeakMap();
export function briefLedgerFor(client: ClientModel): BriefRowLedger {
  const existing=ledgers.get(client);
  if (existing) return existing;
  const next=new BriefRowLedger(); ledgers.set(client,next); return next;
}
