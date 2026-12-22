import { exportSanitizedNetworkDiagnostics, HttpRequestBatcher, httpRequestSpan, LayoutProbeTracker,
  NetworkLinkTelemetryTracker } from '../core/NetworkTelemetry';
import type { HttpRequestBatch, LayoutProbeInput, LayoutSpan, LinkTransaction, NetworkBreadcrumb,
  RequestTimings, SocketEnd, SocketLifecycle } from '../core/NetworkTelemetry';
import { HubTransport } from './HubTransport';
import type { HubRequestMetrics, HubRequestTelemetryObserver, HubSocketLifecycleObserver } from './HubTransport';
import type { NativeNetResilience } from './NativeNetResilience';

// API 26 RCP TimeInfo uses cumulative millisecond offsets from fetch, not
// individual phase durations. A reused connection can omit whole phases.
function phase(start: number, offset?: number): number | undefined {
  if (offset === undefined || !Number.isFinite(offset) || offset <= 0) return undefined;
  return start + offset;
}

export function rcpTimings(start: number, times: Record<string, number>): RequestTimings {
  const dns = phase(start, times['nameLookupTimeMs'] ?? times['dnsTime']);
  const tcp = phase(start, times['connectTimeMs'] ?? times['tcpTime']);
  const tls = phase(start, times['tlsHandshakeTimeMs'] ?? times['tlsTime']);
  return {
    fetchStart: start,
    domainLookupStart: dns === undefined ? undefined : start,
    domainLookupEnd: dns,
    connectStart: tcp === undefined ? undefined : (dns ?? start),
    secureConnectionStart: tls === undefined ? undefined : (tcp ?? dns ?? start),
    connectionEnd: tls ?? tcp,
    requestStart: phase(start, times['preTransferTimeMs'] ?? times['firstSendTime']),
    responseStart: phase(start, times['startTransferTimeMs'] ?? times['firstRecvTime']),
    responseEnd: phase(start, times['totalTimeMs'] ?? times['totalTime'])
  };
}

interface NetworkDiagnostics {
  transactions: Array<LinkTransaction | HttpRequestBatch>;
  breadcrumbs: NetworkBreadcrumb[];
  probes: LayoutSpan[];
  pendingCount: number;
  droppedCount: number;
}

// NativeNetResilience owns collection. This local observer never changes
// routing, opens sockets or uploads. Visibility is independent of reachability.
export class HarmonyNetworkTelemetry {
  private transactions: Array<LinkTransaction | HttpRequestBatch> = [];
  private probes: LayoutSpan[] = [];
  private link: NetworkLinkTelemetryTracker = this.newLink();
  private layout: LayoutProbeTracker = new LayoutProbeTracker();
  private batcher: HttpRequestBatcher = this.newBatcher();
  private active: boolean = false;
  private foreground: boolean = true;
  private collectionEpoch: number = 0;
  private sourceEpoch: number = 0;
  private source?: NativeNetResilience;
  private unsubscribe?: () => void;
  private requestObserver?: HubRequestTelemetryObserver;
  private socketObserver?: HubSocketLifecycleObserver;

  private newLink(): NetworkLinkTelemetryTracker {
    return new NetworkLinkTelemetryTracker((transaction: LinkTransaction) => this.remember(transaction));
  }

  private newBatcher(): HttpRequestBatcher {
    return new HttpRequestBatcher((batch: HttpRequestBatch) => this.remember(batch));
  }

  private remember(transaction: LinkTransaction | HttpRequestBatch): void {
    if (!HubTransport.telemetryEnabled()) return;
    this.transactions.push(transaction);
    if (this.transactions.length > 20) this.transactions.shift();
  }

  private get collecting(): boolean { return this.active && this.foreground && HubTransport.telemetryEnabled(); }

  collectionGeneration(): number { return this.collectionEpoch; }

  private samplePath(expectedCollection?: number, expectedSource?: number): void {
    const source = this.source;
    if (!this.collecting || !source) return;
    if (expectedCollection !== undefined && expectedCollection !== this.collectionEpoch) return;
    if (expectedSource !== undefined && expectedSource !== this.sourceEpoch) return;
    // Read one live snapshot, not a queued event paired with newer cost flags.
    this.link.pathChanged({ online: source.online, bearer: source.bearer,
      expensive: source.online && (source.isExpensive ?? source.bearer === 'cellular'),
      constrained: source.isConstrained });
  }

  attachNetResilience(source: NativeNetResilience): void {
    this.unsubscribe?.();
    this.sourceEpoch++;
    this.source = source;
    this.active = true;
    const collection = this.collectionEpoch;
    const sourceGen = this.sourceEpoch;
    this.unsubscribe = source.subscribe((): void => this.samplePath(collection, sourceGen));
    if (source.bearer !== 'none' || !source.online) this.samplePath(collection, sourceGen);
  }

  attachTransportObservers(): void {
    if (this.requestObserver) return;
    this.active = true;
    const epoch = this.collectionEpoch;
    this.requestObserver = (metrics: HubRequestMetrics): void => {
      if (!this.collecting || epoch !== this.collectionEpoch) return;
      metrics.timings = metrics.timeInfo ? rcpTimings(metrics.fetchMs, metrics.timeInfo) : { fetchStart: metrics.fetchMs };
      const state = this.link.state;
      if (state) {
        metrics.cellular = state.bearer === 'cellular';
        metrics.expensive = state.expensive;
        if (state.constrained !== undefined) metrics.constrained = state.constrained;
      }
      const span = httpRequestSpan(metrics);
      if (span) this.batcher.add(span);
    };
    this.socketObserver = (event: SocketLifecycle, restart: boolean, connectionKey: number, end?: SocketEnd): void => {
      if (!this.active || epoch !== this.collectionEpoch || event === 'ready') return;
      if (!HubTransport.telemetryEnabled() || event === 'closed') {
        this.link.socket(connectionKey, 'closed');
        return;
      }
      // Only a transport-confirmed loss can start a background interval. Queued
      // path notifications and synthetic callbacks cannot turn sleep into a drop.
      const confirmed = end?.peerClosed === true || end?.closeCode !== undefined || end?.errorCode !== undefined;
      if (!this.foreground && !confirmed && event !== 'hello') return;
      if (event === 'drop') {
        this.link.socket(connectionKey, event, restart, Date.now(), { closeCode: end?.closeCode,
          errorCode: end?.errorCode, appState: this.foreground ? 'foreground' : 'background' });
      } else this.link.socket(connectionKey, event, restart, Date.now(), end);
    };
    HubTransport.setRequestTelemetryObserver(this.requestObserver);
    HubTransport.setSocketLifecycleObserver(this.socketObserver, true);
  }

  /** Capture a generation-fenced probe callback at scheduling time so queued probes cannot cross disposal/restart. */
  scheduleLayoutProbe(schedule: (deliver: (input: LayoutProbeInput) => void) => void): void {
    if (!this.collecting) return;
    const epoch = this.collectionEpoch;
    schedule((input: LayoutProbeInput): void => {
      this.recordLayoutProbeForEpoch(input, epoch);
    });
  }

  private recordLayoutProbeForEpoch(input: LayoutProbeInput, expectedEpoch: number): void {
    if (!this.collecting || expectedEpoch !== this.collectionEpoch) return;
    const span = this.layout.record(input);
    if (!span) return;
    this.probes.push(span);
    if (this.probes.length > 20) this.probes.shift();
  }

  recordLayoutProbe(input: LayoutProbeInput, expectedEpoch: number = this.collectionEpoch): void {
    this.recordLayoutProbeForEpoch(input, expectedEpoch);
  }

  onForeground(): void {
    this.foreground = true;
    this.samplePath();
  }

  onBackground(): void {
    this.foreground = false;
    this.batcher.flush('background');
    this.link.onBackground();
  }

  exportDiagnostics(): Record<string, Object> {
    const snapshot: NetworkDiagnostics = { transactions: this.transactions, breadcrumbs: this.link.breadcrumbs,
      probes: this.probes, pendingCount: this.batcher.pendingCount, droppedCount: this.batcher.droppedCount };
    return exportSanitizedNetworkDiagnostics(snapshot);
  }

  dispose(owner?: NativeNetResilience): void {
    if (owner && owner !== this.source) return;
    this.collectionEpoch++;
    this.sourceEpoch++;
    this.active = false;
    this.source = undefined;
    if (this.requestObserver && this.socketObserver) {
      HubTransport.detachTelemetryObservers(this.requestObserver, this.socketObserver);
    }
    this.requestObserver = undefined;
    this.socketObserver = undefined;
    this.unsubscribe?.();
    this.unsubscribe = undefined;
    this.batcher.dispose();
    this.transactions = [];
    this.probes = [];
    this.link = this.newLink();
    this.layout = new LayoutProbeTracker();
    this.batcher = this.newBatcher();
  }
}

export const harmonyNetworkTelemetry = new HarmonyNetworkTelemetry();
