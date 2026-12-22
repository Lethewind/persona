/** Process-local capture signal. Do not restore a running microphone from the widget cache. */
class WidgetRecordingClock {
  private profile: string = '';
  private manager: string = '';
  private startedAt: number = 0;

  set(profile: string, manager: string, startedAtEpochMs: number): void {
    this.profile = profile;
    this.manager = manager;
    this.startedAt = Number.isSafeInteger(startedAtEpochMs) && startedAtEpochMs > 0 ? startedAtEpochMs : 0;
  }

  startFor(profile: string, manager: string): number {
    return profile && profile === this.profile && manager === this.manager ? this.startedAt : 0;
  }
}

export const widgetRecordingClock: WidgetRecordingClock = new WidgetRecordingClock();
