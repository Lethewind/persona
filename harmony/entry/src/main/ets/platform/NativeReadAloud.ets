import { common } from '@kit.AbilityKit';
import { TextReader } from '@kit.SpeechKit';
import { textToSpeech } from '@kit.CoreSpeechKit';
import { buildReadAloudBody, detectSpeechLocale, normalizeSpeechLocale, splitSpeechChunks, SpeechChunk } from '../core/ReplySpeechText';
import { EffectiveHandSide } from '../core/HandPreference';
import { tr } from '../design/Strings';
import { toastCenter } from '../models/ToastCenter';
import { nativeHandPreference } from './NativeHandPreference';

@ObservedV2
export class NativeReadAloudController {
  @Trace active: boolean = false;
  @Trace activeArticleId: string = '';

  private readerInitialized: boolean = false;
  private readerAlignment: EffectiveHandSide | '' = '';
  private readerEpoch: number = 0;
  private textReaderOwnerEpoch: number = 0;
  private ttsEngine: textToSpeech.TextToSpeechEngine | undefined = undefined;
  private ttsLocale: string = '';
  private ttsQueue: SpeechChunk[] = [];
  private ttsQueueIndex: number = 0;
  private speakEpoch: number = 0;

  private isTextReaderSupported(): boolean {
    try {
      return canIUse('SystemCapability.AI.Component.TextReader');
    } catch (_) {
      return false;
    }
  }

  private isCoreSpeechSupported(): boolean {
    try {
      return canIUse('SystemCapability.AI.TextToSpeech');
    } catch (_) {
      return false;
    }
  }

  private minibarAlignment(side: EffectiveHandSide): TextReader.BarAlignment {
    return side === 'left' ? TextReader.BarAlignment.LEFT : TextReader.BarAlignment.RIGHT;
  }

  private async releaseTextReader(): Promise<void> {
    this.readerEpoch++;
    this.textReaderOwnerEpoch = 0;
    if (!this.readerInitialized) return;
    try { TextReader.off('stop'); } catch (_) {}
    try { TextReader.off('release'); } catch (_) {}
    try { TextReader.off('stateChange'); } catch (_) {}
    try { await TextReader.release(); } catch (_) {}
    this.readerInitialized = false;
    this.readerAlignment = '';
  }

  private async ensureTextReader(
    context: common.Context,
    side: EffectiveHandSide,
    expectedEpoch: number
  ): Promise<boolean> {
    if (!this.isTextReaderSupported()) return false;
    if (this.readerInitialized && this.readerAlignment !== side) {
      await this.releaseTextReader();
      if (expectedEpoch !== this.speakEpoch) return false;
    }
    if (this.readerInitialized) return true;
    const rEpoch = this.readerEpoch;
    try {
      await TextReader.init(context as common.BaseContext, {
        isVoiceBrandVisible: false,
        keepBackgroundRunning: true,
        isMinibarNeeded: true,
        minibarParams: {
          defaultAlignment: this.minibarAlignment(side)
        }
      });
      if (this.readerEpoch !== rEpoch) {
        try { await TextReader.release(); } catch (_) {}
        this.readerInitialized = false;
        this.readerAlignment = '';
        return false;
      }
      TextReader.on('stop', () => {
        this.active = false;
        this.activeArticleId = '';
      });
      TextReader.on('release', () => {
        this.readerInitialized = false;
        this.active = false;
        this.activeArticleId = '';
      });
      TextReader.on('stateChange', (state: TextReader.ReadState) => {
        const playing = state.state === 1;
        this.active = playing;
        if (!playing) {
          this.activeArticleId = '';
        }
      });
      this.readerInitialized = true;
      this.readerAlignment = side;
      return true;
    } catch (_) {
      this.readerInitialized = false;
      this.readerAlignment = '';
      return false;
    }
  }

  private shutdownTtsEngine(): void {
    const engine = this.ttsEngine;
    this.ttsEngine = undefined;
    this.ttsLocale = '';
    this.ttsQueue = [];
    this.ttsQueueIndex = 0;
    if (!engine) return;
    try { engine.stop(); } catch (_) {}
    try { engine.shutdown(); } catch (_) {}
  }

  private async speakViaCoreSpeech(markdown: string, epoch: number, preferredLocale?: string): Promise<boolean> {
    if (!this.isCoreSpeechSupported()) return false;
    const chunks = splitSpeechChunks(markdown, 420, preferredLocale);
    if (chunks.length === 0) return false;
    const chunkLocale = chunks[0].locale;
    const primaryLocale = chunkLocale === 'ja-JP' ? 'ja-JP' : chunkLocale === 'zh-CN' ? 'zh-CN' : 'en-US';
    const person = primaryLocale === 'zh-CN' ? 13 : 8;

    try {
      if (this.ttsEngine && this.ttsLocale !== primaryLocale) {
        this.shutdownTtsEngine();
      }
      if (!this.ttsEngine) {
        const created = await textToSpeech.createEngine({
          language: primaryLocale,
          person: person,
          online: 1,
          extraParams: {
            style: 'interaction-broadcast',
            locate: 'CN',
            name: 'PersonaReadAloud',
            isBackStage: true
          }
        });
        if (epoch !== this.speakEpoch) {
          try { created.stop(); } catch (_) {}
          try { created.shutdown(); } catch (_) {}
          return false;
        }
        if (this.ttsEngine) {
          this.shutdownTtsEngine();
        }
        this.ttsEngine = created;
        this.ttsLocale = primaryLocale;
      }
      if (epoch !== this.speakEpoch || !this.ttsEngine) return false;
      this.ttsQueue = chunks;
      this.ttsQueueIndex = 0;

      const engine = this.ttsEngine;
      engine.setListener({
        onStart: (_requestId: string, _res: textToSpeech.StartResponse) => {
          if (epoch === this.speakEpoch) {
            this.active = true;
          }
        },
        onComplete: (_requestId: string, res: textToSpeech.CompleteResponse) => {
          if (epoch !== this.speakEpoch || res.type !== 1) return;
          this.ttsQueueIndex++;
          if (this.ttsQueueIndex < this.ttsQueue.length) {
            this.speakNextTtsChunk(epoch);
          } else {
            this.active = false;
            this.activeArticleId = '';
          }
        },
        onStop: (_requestId: string, _res: textToSpeech.StopResponse) => {
          if (epoch === this.speakEpoch) {
            this.active = false;
            this.activeArticleId = '';
          }
        },
        onError: (_requestId: string, _errorCode: number, _errorMessage: string) => {
          if (epoch === this.speakEpoch) {
            this.active = false;
            this.activeArticleId = '';
            toastCenter.show(tr('read_aloud_unavailable'));
          }
        }
      });
      this.active = true;
      this.speakNextTtsChunk(epoch);
      return true;
    } catch (_) {
      if (epoch === this.speakEpoch) {
        this.shutdownTtsEngine();
      }
      return false;
    }
  }

  private speakNextTtsChunk(epoch: number): void {
    if (epoch !== this.speakEpoch || !this.ttsEngine) return;
    if (this.ttsQueueIndex >= this.ttsQueue.length) {
      this.active = false;
      this.activeArticleId = '';
      return;
    }
    const chunk = this.ttsQueue[this.ttsQueueIndex];
    try {
      this.ttsEngine.speak(chunk.text, {
        requestId: 'persona' + String(epoch) + 'c' + String(this.ttsQueueIndex),
        extraParams: {
          style: 'interaction-broadcast',
          locate: 'CN',
          name: 'PersonaReadAloud',
          isBackStage: true
        }
      });
    } catch (_) {
      this.active = false;
      this.activeArticleId = '';
      toastCenter.show(tr('read_aloud_unavailable'));
    }
  }

  async speak(
    context: common.Context | undefined,
    markdown: string,
    title: string = '',
    articleId: string = 'persona-reply',
    preferredLocale?: string
  ): Promise<boolean> {
    const body = buildReadAloudBody(markdown);
    if (!body) {
      toastCenter.show(tr('read_aloud_unavailable'));
      return false;
    }
    const epoch = ++this.speakEpoch;
    await this.stopInternal(false);
    if (epoch !== this.speakEpoch) return false;

    const cleanTitle = (title || tr('persona')).trim().slice(0, 80) || 'Persona';
    const side = nativeHandPreference.effectiveSide;
    this.activeArticleId = articleId;

    if (context && await this.ensureTextReader(context, side, epoch)) {
      if (epoch !== this.speakEpoch) return false;
      try {
        const readInfo: TextReader.ReadInfo = {
          id: articleId,
          title: { text: cleanTitle, isClickable: false },
          bodyInfo: body
        };
        this.textReaderOwnerEpoch = epoch;
        await TextReader.start([readInfo], articleId);
        if (epoch !== this.speakEpoch) {
          if (this.textReaderOwnerEpoch === 0 || this.textReaderOwnerEpoch === epoch) {
            this.textReaderOwnerEpoch = 0;
            try { await TextReader.stop(); } catch (_) {}
          }
          return false;
        }
        this.active = true;
        return true;
      } catch (_) {
        if (this.textReaderOwnerEpoch === epoch) this.textReaderOwnerEpoch = 0;
      }
    }

    if (epoch !== this.speakEpoch) return false;
    const fallbackLocale = normalizeSpeechLocale(preferredLocale, body) || detectSpeechLocale(body);
    if (fallbackLocale && await this.speakViaCoreSpeech(markdown, epoch, preferredLocale)) {
      return true;
    }

    if (epoch === this.speakEpoch) {
      this.active = false;
      this.activeArticleId = '';
      toastCenter.show(tr('read_aloud_unavailable'));
    }
    return false;
  }

  pause(): void {
    if (this.readerInitialized) {
      try {
        TextReader.pause();
        this.active = false;
      } catch (_) {}
    }
  }

  private async stopInternal(bumpEpoch: boolean): Promise<void> {
    if (bumpEpoch) this.speakEpoch++;
    this.textReaderOwnerEpoch = 0;
    this.active = false;
    this.activeArticleId = '';
    if (this.readerInitialized) {
      try {
        await TextReader.stop();
      } catch (_) {}
    }
    this.shutdownTtsEngine();
  }

  async stop(): Promise<void> {
    await this.stopInternal(true);
  }

  async shutdown(): Promise<void> {
    this.readerEpoch++;
    await this.stopInternal(true);
    await this.releaseTextReader();
  }
}

export const nativeReadAloud: NativeReadAloudController = new NativeReadAloudController();
