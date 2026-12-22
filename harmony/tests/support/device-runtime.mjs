import {registerHooks, stripTypeScriptTypes} from 'node:module';
import {existsSync, readFileSync} from 'node:fs';

const BASE_CAPABILITIES = [
  'SystemCapability.Location.Location.Geocoder',
  'SystemCapability.Notification.ReminderAgent',
  'SystemCapability.MiscServices.Pasteboard',
  'SystemCapability.Applications.CalendarData'
];

const EXTENDED_CAPABILITIES = [
  'SystemCapability.Health.HealthStore',
  'SystemCapability.Health.HealthService',
  'SystemCapability.FileManagement.PhotoAccessHelper.Core',
  'SystemCapability.Map.Core',
  'SystemCapability.Multimedia.AVSession.Core',
  'SystemCapability.Multimedia.AVSession.Manager',
  'SystemCapability.Ability.AbilityRuntime.Core',
  'SystemCapability.Telephony.CallManager',
  'SystemCapability.Applications.Contacts',
  'SystemCapability.AI.OCR.TextRecognition',
  'SystemCapability.AI.Component.DocScan',
  'SystemCapability.AI.NaturalLanguage.TextProcessing',
  'SystemCapability.MiscServices.ScreenLock'
];

const PERMISSIONS = {
  contacts: 'ohos.permission.READ_CONTACTS',
  contactsWrite: 'ohos.permission.WRITE_CONTACTS',
  calendarRead: 'ohos.permission.READ_CALENDAR',
  calendarWrite: 'ohos.permission.WRITE_CALENDAR',
  location: 'ohos.permission.APPROXIMATELY_LOCATION',
  clipboardRead: 'ohos.permission.READ_PASTEBOARD',
  microphone: 'ohos.permission.MICROPHONE',
  photosRead: 'ohos.permission.READ_IMAGEVIDEO'
};

function makeEmitter() {
  const listeners = new Map();
  return {
    on(name, callback) { listeners.set(name, callback); },
    off(name, callback) { if (listeners.get(name) === callback) listeners.delete(name); },
    listener(name) { return listeners.get(name); }
  };
}

function copyBuffer(source) {
  const bytes = new Uint8Array(source);
  const result = new ArrayBuffer(bytes.length);
  new Uint8Array(result).set(bytes);
  return result;
}

export const audioHarness = {
  rendererCalls: 0,
  capturerCalls: 0,
  renderers: [],
  capturers: [],
  delayNextRenderer: false,
  pendingRenderer: undefined,
  createAudioRenderer(options) {
    this.rendererCalls++;
    return new Promise((resolve) => {
      const finish = () => {
        const events = makeEmitter();
        const renderer = {
          options,
          state: audioApi.AudioState.STATE_STOPPED,
          flushCalls: 0,
          released: false,
          on: events.on,
          off: events.off,
          async start() { this.state = audioApi.AudioState.STATE_RUNNING; },
          async stop() { this.state = audioApi.AudioState.STATE_STOPPED; },
          async release() { this.released = true; },
          async flush() { this.flushCalls++; },
          drain(length) {
            const data = new ArrayBuffer(length);
            const callback = events.listener('writeData');
            const result = callback ? callback(data) : undefined;
            return {data: new Uint8Array(data), result};
          }
        };
        this.renderers.push(renderer);
        resolve(renderer);
      };
      if (this.delayNextRenderer) {
        this.delayNextRenderer = false;
        this.pendingRenderer = finish;
      } else finish();
    });
  },
  resolveRenderer() {
    const finish = this.pendingRenderer;
    this.pendingRenderer = undefined;
    if (finish) finish();
  },
  async createAudioCapturer(options) {
    this.capturerCalls++;
    const events = makeEmitter();
    const capturer = {
      options,
      state: audioApi.AudioState.STATE_STOPPED,
      released: false,
      on: events.on,
      off: events.off,
      async start() { this.state = audioApi.AudioState.STATE_RUNNING; },
      async stop() { this.state = audioApi.AudioState.STATE_STOPPED; },
      async release() { this.released = true; },
      emitRead(data) { events.listener('readData')?.(copyBuffer(data)); },
      readSnapshot() { return events.listener('readData'); }
    };
    this.capturers.push(capturer);
    return capturer;
  },
  reset() {
    this.rendererCalls = 0;
    this.capturerCalls = 0;
    this.renderers.length = 0;
    this.capturers.length = 0;
    this.delayNextRenderer = false;
    this.pendingRenderer = undefined;
  }
};

const audioApi = {
  AudioChannel: {CHANNEL_1: 1},
  AudioSampleFormat: {SAMPLE_FORMAT_S16LE: 1},
  AudioEncodingType: {ENCODING_TYPE_RAW: 1},
  StreamUsage: {STREAM_USAGE_VOICE_COMMUNICATION: 1},
  SourceType: {SOURCE_TYPE_VOICE_COMMUNICATION: 1},
  AudioState: {STATE_RUNNING: 'running', STATE_STOPPED: 'stopped'},
  AudioDataCallbackResult: {VALID: 0},
  createAudioRenderer(options) { return audioHarness.createAudioRenderer(options); },
  createAudioCapturer(options) { return audioHarness.createAudioCapturer(options); }
};

const permissionCodes = {granted: 0, not_determined: 1, denied: 2, restricted: 3, invalid: 99};

export const native = {
  capabilities: new Map(),
  permissions: new Map(),
  permissionRequests: [],
  onPermissionRequest: undefined,
  preferenceValues: new Map(),
  contacts: {queryCount: 0},
  clipboard: {writes: [], text: '', mime: 'text/plain', changeCount: 0, writeGate: undefined, patterns: [], readCount: 0},
  repositoryCalls: [],
  extensionList: {extensions: [{id: 'voice.extension', kind: 'voice', status: 'running'}]},
  extensionInfo: {protocol: 2, features: ['resume']},
  decisionRefreshes: 0,
  decisionMutations: 0,
  uuidCounter: 1,
  screenLocked: false,
  notificationsPublished: [],
  healthSamples: [],
  healthWorkouts: [],
  healthSleep: [],
  healthSaved: [],
  healthReadRequests: [],
  healthDataSources: [],
  healthGrantedIds: [],
  photosAssets: [],
  photoCursorReads: 0,
  photoGetAllCalls: 0,
  mapsSites: [],
  mapsRoutes: [],
  mapsTransitRoutes: [],
  mapsOpened: [],
  avCommands: [],
  avMetadata: {title: 'Synthetic Track', artist: 'Synthetic Artist', album: 'Synthetic Album', duration: 210000},
  avPlaybackState: {state: 2, position: {elapsedTime: 45000}},
  callsMade: [],
  voiceCapable: true,
  startedAbilities: [],
  ocrResult: {value: 'Detected line one\nDetected line two', blocks: [{value: 'Detected line one\nDetected line two', lines: [{value: 'Detected line one', cornerPoints: [{x: 0, y: 0}, {x: 100, y: 0}, {x: 100, y: 20}, {x: 0, y: 20}]}]}]},
  nlpEntities: [],
  deviceInfo: {
    productModel: 'Harmony Test Phone', productModelAlias: 'Harmony Test Phone',
    softwareModel: 'Harmony Test Phone', productSeries: 'Harmony', brand: 'Test', osFullName: 'HarmonyOS 7',
    sdkApiVersion: 26
  },
  batteryInfo: {chargingStatus: 0, batterySOC: 75},
  audioHarness,
  audioApi,
  canIUse(cap) {
    return this.capabilities.get(cap) === true;
  },
  setCapability(cap, enabled) {
    this.capabilities.set(cap, !!enabled);
  },
  enableAllCapabilities() {
    for (const cap of [...BASE_CAPABILITIES, ...EXTENDED_CAPABILITIES]) this.capabilities.set(cap, true);
  },
  reset() {
    this.capabilities.clear();
    for (const cap of BASE_CAPABILITIES) this.capabilities.set(cap, true);
    this.alarmAllowed = false;
    this.alarmNext = 0;
    this.alarmRows = [];
    this.permissions.clear();
    for (const [key, perm] of Object.entries(PERMISSIONS)) {
      if (key === 'photosRead') continue;
      this.permissions.set(perm, permissionCodes.granted);
    }
    this.permissionRequests.length = 0;
    this.preferenceValues.clear();
    this.contacts.queryCount = 0;
    this.clipboard.writes.length = 0;
    this.clipboard.text = '';
    this.clipboard.mime = 'text/plain';
    this.clipboard.changeCount = 0;
    this.clipboard.writeGate = undefined;
    this.clipboard.patterns = [];
    this.clipboard.readCount = 0;
    this.repositoryCalls.length = 0;
    this.extensionList = {extensions: [{id: 'voice.extension', kind: 'voice', status: 'running'}]};
    this.extensionInfo = {protocol: 2, features: ['resume']};
    this.decisionRefreshes = 0;
    this.decisionMutations = 0;
    this.uuidCounter = 1;
    this.screenLocked = false;
    this.notificationsPublished = [];
    this.healthSamples = [];
    this.healthWorkouts = [];
    this.healthSleep = [];
    this.healthSaved = [];
    this.healthReadRequests = [];
    this.healthDataSources = [];
    this.healthGrantedIds = [1001, 1002, 1003, 1004, 1005, 1006, 1007, 1008, 1009, 1010, 1011, 2001, 3001];
    this.photosAssets = [];
    this.photoCursorReads = 0;
    this.photoGetAllCalls = 0;
    this.mapsSites = [];
    this.mapsRoutes = [];
    this.mapsTransitRoutes = [];
    this.mapsOpened = [];
    this.avCommands = [];
    this.avMetadata = {title: 'Synthetic Track', artist: 'Synthetic Artist', album: 'Synthetic Album', duration: 210000};
    this.avPlaybackState = {state: 2, position: {elapsedTime: 45000}};
    this.callsMade = [];
    this.voiceCapable = true;
    this.startedAbilities = [];
    this.ocrResult = {value: 'Detected line one\nDetected line two', blocks: [{value: 'Detected line one\nDetected line two', lines: [{value: 'Detected line one', cornerPoints: [{x: 0, y: 0}, {x: 100, y: 0}, {x: 100, y: 20}, {x: 0, y: 20}]}]}]};
    this.nlpEntities = [];
    Object.assign(this.deviceInfo, {
      productModel: 'Harmony Test Phone', productModelAlias: 'Harmony Test Phone',
      softwareModel: 'Harmony Test Phone', productSeries: 'Harmony', brand: 'Test', osFullName: 'HarmonyOS 7',
      sdkApiVersion: 26
    });
    this.batteryInfo.chargingStatus = 0;
    this.batteryInfo.batterySOC = 75;
    this.audioHarness.reset();
    this.onPermissionRequest = undefined;
  },
  setPermission(permission, status) { this.permissions.set(permission, permissionCodes[status] ?? permissionCodes.invalid); }
};

native.reset();
globalThis.canIUse = (cap) => native.canIUse(cap);
globalThis.__personaDeviceTest = native;

const abilityAccessCtrl = {
  PermissionStatus: {GRANTED: 0, NOT_DETERMINED: 1, DENIED: 2, RESTRICTED: 3},
  createAtManager() {
    return {
      getSelfPermissionStatus(permission) { return native.permissions.get(permission) ?? 99; },
      async requestPermissionsFromUser(context, permissions) {
        native.permissionRequests.push({kind: 'user', context, permissions: [...permissions]});
        if (native.onPermissionRequest) await native.onPermissionRequest('user', permissions);
      },
      async requestPermissionOnSetting(context, permissions) {
        native.permissionRequests.push({kind: 'settings', context, permissions: [...permissions]});
        if (native.onPermissionRequest) await native.onPermissionRequest('settings', permissions);
      }
    };
  }
};

const preferences = {
  async getPreferences(_context, name = 'default') {
    const prefix = String(name) + ':';
    return {
      getSync(key, fallback) {
        const full = prefix + key;
        if (native.preferenceValues.has(full)) return native.preferenceValues.get(full);
        return native.preferenceValues.get(key) ?? fallback;
      },
      async get(key, fallback) {
        const full = prefix + key;
        if (native.preferenceValues.has(full)) return native.preferenceValues.get(full);
        return native.preferenceValues.get(key) ?? fallback;
      },
      putSync(key, value) {
        native.preferenceValues.set(prefix + key, value);
        native.preferenceValues.set(key, value);
      },
      async put(key, value) {
        native.preferenceValues.set(prefix + key, value);
        native.preferenceValues.set(key, value);
      },
      async flush() {}
    };
  }
};

const dataSharePredicates = {
  DataSharePredicates: class DataSharePredicates {
    constructor() { this._equals = new Map(); }
    greaterThanOrEqualTo() { return this; }
    orderByDesc() { return this; }
    equalTo(field, value) { this._equals.set(field, value); return this; }
    limit() { return this; }
  }
};

const util = {
  generateRandomUUID() {
    const suffix = String(native.uuidCounter++).padStart(12, '0');
    return '00000000-0000-4000-8000-' + suffix;
  },
  Base64Helper: class Base64Helper {
    encodeToStringSync(bytes) {
      return Buffer.from(bytes).toString('base64');
    }
  }
};

const contact = {
  Contact: {INVALID_CONTACT_ID: -1}, Attribute: {ATTR_NAME: 4, ATTR_ORGANIZATION: 7, ATTR_PHONE: 8, ATTR_EMAIL: 1},
  Event: {EVENT_BIRTHDAY: 1},
  async queryContacts() { native.contacts.queryCount++; return []; }
};

const calendarManager = {
  EventType: {NORMAL: 0},
  RecurrenceFrequency: {YEARLY: 0, MONTHLY: 1, WEEKLY: 2, DAILY: 3},
  EventFilter: {filterByTime(start, end) { return {start, end}; }, filterById(ids) { return {ids}; }},
  getCalendarManager() {
    return {async getAllCalendars() { return []; }, async getCalendar() { return undefined; }};
  }
};

const pasteboard = {
  MIMETYPE_TEXT_PLAIN: 'text/plain',
  Pattern: {URL: 0, NUMBER: 1, EMAIL_ADDRESS: 2, HTTP_URL: 3, FLIGHT_NUMBER: 4},
  createData(mimeType, text) { return {mimeType, text}; },
  getSystemPasteboard() {
    return {
      getChangeCount() { return native.clipboard.changeCount; },
      async detectPatterns(wanted) {
        return (native.clipboard.patterns || []).filter((p) => wanted.includes(p));
      },
      async getData() {
        native.clipboard.readCount++;
        return {getPrimaryMimeType() { return native.clipboard.mime; }, getPrimaryText() { return native.clipboard.text; }};
      },
      async setData(data) {
        native.clipboard.writes.push(data.text);
        native.clipboard.text = data.text;
        native.clipboard.mime = data.mimeType;
        native.clipboard.changeCount++;
        if (native.clipboard.writeGate) await native.clipboard.writeGate;
      }
    };
  }
};

const screenLock = {
  async isScreenLocked() { return native.screenLocked === true; }
};

const fileIo = {
  OpenMode: {READ_ONLY: 0},
  openSync(uri) { return {fd: 42, uri}; },
  closeSync() {}
};

const image = {
  PixelMapFormat: {RGBA_8888: 3},
  createImageSource() {
    return {
      async getImageInfo() { return {size: {width: 1600, height: 1200}}; },
      async createPixelMap() { return {async release() {}}; },
      async release() {}
    };
  },
  createImagePacker() {
    return {
      async packToData() { return new Uint8Array([0xff, 0xd8, 0xff, 0xd9]).buffer; },
      async release() {}
    };
  }
};

const healthStore = {
  DeviceCategory: {MANUAL_INPUT: 0},
  samplePointHelper: {
    dailyActivities: {DATA_TYPE: {id: 1001, name: 'dailyActivities'}},
    heartRate: {DATA_TYPE: {id: 1002, name: 'heartRate'}},
    restingHeartRate: {DATA_TYPE: {id: 1003, name: 'restingHeartRate'}},
    heartRateVariability: {DATA_TYPE: {id: 1004, name: 'heartRateVariability'}},
    bloodOxygenSaturation: {DATA_TYPE: {id: 1005, name: 'bloodOxygenSaturation'}},
    bodyTemperature: {DATA_TYPE: {id: 1006, name: 'bodyTemperature'}},
    skinTemperature: {DATA_TYPE: {id: 1007, name: 'skinTemperature'}},
    height: {DATA_TYPE: {id: 1008, name: 'height'}},
    weight: {DATA_TYPE: {id: 1009, name: 'weight'}},
    stress: {DATA_TYPE: {id: 1010, name: 'stress'}},
    bloodPressure: {DATA_TYPE: {id: 1011, name: 'bloodPressure'}}
  },
  exerciseSequenceHelper: {
    DATA_TYPE: {id: 2001, name: 'exerciseSequence'},
    walking: {EXERCISE_TYPE: {id: 257, name: 'walking'}},
    indoorWalking: {EXERCISE_TYPE: {id: 281, name: 'indoorWalking'}},
    running: {EXERCISE_TYPE: {id: 258, name: 'running'}},
    indoorRunning: {EXERCISE_TYPE: {id: 264, name: 'indoorRunning'}},
    trailRunning: {EXERCISE_TYPE: {id: 280, name: 'trailRunning'}},
    cycling: {EXERCISE_TYPE: {id: 259, name: 'cycling'}},
    indoorCycling: {EXERCISE_TYPE: {id: 265, name: 'indoorCycling'}},
    spinning: {EXERCISE_TYPE: {id: 271, name: 'spinning'}},
    hiking: {EXERCISE_TYPE: {id: 260, name: 'hiking'}},
    mountainHike: {EXERCISE_TYPE: {id: 282, name: 'mountainHike'}},
    poolSwim: {EXERCISE_TYPE: {id: 262, name: 'poolSwim'}},
    openWaterSwim: {EXERCISE_TYPE: {id: 266, name: 'openWaterSwim'}},
    sports: {
      YOGA: {id: 274, name: 'yoga'},
      STRENGTH_TRAINING: {id: 273, name: 'strength_training'},
      HIIT: {id: 275, name: 'interval_training'}
    }
  },
  healthSequenceHelper: {sleepRecord: {DATA_TYPE: {id: 3001, name: 'sleepRecord'}}},
  async init() {},
  async readDataSource(req = {}) {
    if (req.bundleName) {
      return native.healthDataSources.filter((ds) => ds.appInfo?.bundleName === req.bundleName);
    }
    return native.healthDataSources.slice();
  },
  async insertDataSource(ds) {
    const id = 'ds-' + String(native.healthDataSources.length + 1);
    native.healthDataSources.push({dataSourceId: id, appInfo: {bundleName: 'com.example.persona.harmony'}, deviceInfo: ds.deviceInfo});
    return id;
  },
  async getAuthorizations(req) {
    const granted = (req.readDataTypes || []).filter((dt) => native.healthGrantedIds.includes(dt.id));
    return {readDataTypes: granted, writeDataTypes: []};
  },
  async requestAuthorizations(_ctx, req) {
    for (const dt of (req.readDataTypes || [])) {
      if (!native.healthGrantedIds.includes(dt.id)) native.healthGrantedIds.push(dt.id);
    }
    return {readDataTypes: req.readDataTypes || [], writeDataTypes: req.writeDataTypes || []};
  },
  async readData(req) {
    native.healthReadRequests.push({...req});
    if ('exerciseType' in req) {
      const spanDays = (req.endTime - req.startTime) / 86400000;
      if (spanDays > 31.01) throw new Error('HealthStore 31-day span limit exceeded');
      return native.healthWorkouts.filter((w) => {
        if (w.endTime < req.startTime || w.startTime > req.endTime) return false;
        if (Array.isArray(req.exerciseType)) {
          return req.exerciseType.some((t) => t.id === w.exerciseType?.id);
        }
        if (req.exerciseType && typeof req.exerciseType.id === 'number') {
          return req.exerciseType.id === w.exerciseType?.id;
        }
        return true;
      }).map((w) => (req.readOptions?.withDetails ? w : {...w, details: undefined}));
    }
    if (req.healthSequenceDataType) {
      const spanDays = (req.endTime - req.startTime) / 86400000;
      if (spanDays > 31.01) throw new Error('HealthStore 31-day span limit exceeded');
      return native.healthSleep.filter((s) => s.endTime >= req.startTime && s.startTime <= req.endTime);
    }
    const targetId = req.samplePointDataType?.id;
    return native.healthSamples.filter((s) => !targetId || !s.dataType || s.dataType.id === targetId);
  },
  async saveData(sample) {
    native.healthSaved.push(sample);
  }
};

const photoAccessHelper = {
  PhotoKeys: {
    URI: 'uri', PHOTO_TYPE: 'media_type', DISPLAY_NAME: 'display_name',
    DATE_ADDED: 'date_added', WIDTH: 'width', HEIGHT: 'height', DURATION: 'duration', FAVORITE: 'is_favorite'
  },
  PhotoType: {IMAGE: 1, VIDEO: 2},
  PhotoViewMIMETypes: {IMAGE_TYPE: 'image/*'},
  PhotoViewPicker: class PhotoViewPicker {
    async select() { return {photoUris: []}; }
  },
  getPhotoAccessHelper() {
    return {
      async getAssets(options = {}) {
        const uriFilter = options.predicates?._equals?.get('uri');
        const matched = (uriFilter
          ? native.photosAssets.filter((a) => a.uri === uriFilter)
          : native.photosAssets
        ).map((a) => ({
          uri: a.uri,
          photoType: a.photoType ?? 1,
          displayName: a.displayName ?? 'IMG_001.jpg',
          get(key) { return a[key]; }
        }));
        let idx = -1;
        return {
          getCount() { return matched.length; },
          async getFirstObject() {
            idx = 0;
            native.photoCursorReads++;
            return matched[0];
          },
          async getNextObject() {
            idx++;
            native.photoCursorReads++;
            return matched[idx];
          },
          async getAllObjects() {
            native.photoGetAllCalls++;
            return matched.slice();
          },
          close() {}
        };
      },
      async release() {}
    };
  }
};

const site = {
  async nearbySearch(_ctx, params) {
    return {totalCount: native.mapsSites.length, sites: native.mapsSites.slice(0, params.pageSize || 20)};
  }
};

const navi = {
  async getDrivingRoutes() { return {routes: native.mapsRoutes.slice()}; },
  async getWalkingRoutes() { return {routes: native.mapsRoutes.slice()}; },
  async getTransitRoutes() { return {routes: native.mapsTransitRoutes.slice()}; }
};

const petalMaps = {
  VehicleType: {DRIVING: 0, WALKING: 1, CYCLING: 2, TRANSIT: 3},
  async openMapNavi(_ctx, params) { native.mapsOpened.push({kind: 'navi', params}); },
  async openMapRoutePlan(_ctx, params) { native.mapsOpened.push({kind: 'route_plan', params}); }
};

const avSession = {
  PlaybackState: {
    PLAYBACK_STATE_INITIAL: 0, PLAYBACK_STATE_PREPARE: 1, PLAYBACK_STATE_PLAY: 2,
    PLAYBACK_STATE_PAUSE: 3, PLAYBACK_STATE_STOP: 6, PLAYBACK_STATE_BUFFERING: 11
  },
  async getAllSessionDescriptors() { return [{sessionId: 'sess-1', isActive: true}]; },
  async createController() {
    return {
      async sendControlCommand(cmd) {
        native.avCommands.push(cmd);
        if (cmd.command === 'pause') native.avPlaybackState.state = 3;
        if (cmd.command === 'play') native.avPlaybackState.state = 2;
      },
      async getAVPlaybackState() { return native.avPlaybackState; },
      async getAVMetadata() { return native.avMetadata; }
    };
  }
};

const telephonyCall = {
  hasVoiceCapability() { return native.voiceCapable; },
  async makeCall(_ctx, number) { native.callsMade.push(number); }
};

const textRecognition = {
  async init() { return true; },
  async recognizeText() { return native.ocrResult; },
  async release() {}
};

const textProcessing = {
  async getEntity() { return native.nlpEntities.slice(); }
};

const EntityType = {
  DATETIME: 'datetime', LOCATION: 'location', URL: 'url', EMAIL: 'email', PHONE_NO: 'phoneNo'
};

const wantAgent = {
  OperationType: {START_ABILITY: 2},
  WantAgentFlags: {UPDATE_PRESENT_FLAG: 1},
  async getWantAgent(info) { return info; }
};

const kitSources = {
  '@kit.AbilityKit': 'export const common = {}; export const Want = {}; export const wantAgent = globalThis.__personaDeviceTest.wantAgent; export const abilityAccessCtrl = globalThis.__personaDeviceTest.abilityAccessCtrl; export const bundleManager = globalThis.__personaDeviceTest.bundleManager; export const Permissions = {};',
  '@kit.ArkData': 'export const preferences = globalThis.__personaDeviceTest.preferences; export const dataSharePredicates = globalThis.__personaDeviceTest.dataSharePredicates;',
  '@kit.ArkTS': 'export const util = globalThis.__personaDeviceTest.util;',
  '@kit.AVSessionKit': 'export const avSession = globalThis.__personaDeviceTest.avSession;',
  '@kit.NotificationKit': 'export const notificationManager = globalThis.__personaDeviceTest.phoneNotification;',
  '@kit.BackgroundTasksKit': 'export const reminderAgentManager = globalThis.__personaDeviceTest.phoneReminder;',
  '@kit.AudioKit': 'export const audio = globalThis.__personaDeviceTest.audioApi;',
  '@kit.CalendarKit': 'export const calendarManager = globalThis.__personaDeviceTest.calendarManager;',
  '@kit.ContactsKit': 'export const contact = globalThis.__personaDeviceTest.contact;',
  '@kit.CoreFileKit': 'export const storageStatistics = globalThis.__personaDeviceTest.storageStatistics; export const fileIo = globalThis.__personaDeviceTest.fileIo;',
  '@kit.CoreVisionKit': 'export const textRecognition = globalThis.__personaDeviceTest.textRecognition;',
  '@kit.HealthServiceKit': 'export const healthStore = globalThis.__personaDeviceTest.healthStore;',
  '@kit.ImageKit': 'export const image = globalThis.__personaDeviceTest.image;',
  '@kit.LocalizationKit': 'export const i18n = globalThis.__personaDeviceTest.i18n; export const resourceManager = {};',
  '@kit.LocationKit': 'export const geoLocationManager = globalThis.__personaDeviceTest.geoLocationManager;',
  '@kit.MapKit': 'export const mapCommon = {}; export const site = globalThis.__personaDeviceTest.site; export const navi = globalThis.__personaDeviceTest.navi; export const petalMaps = globalThis.__personaDeviceTest.petalMaps;',
  '@kit.MediaLibraryKit': 'export const photoAccessHelper = globalThis.__personaDeviceTest.photoAccessHelper;',
  '@kit.NaturalLanguageKit': 'export const textProcessing = globalThis.__personaDeviceTest.textProcessing; export const EntityType = globalThis.__personaDeviceTest.EntityType;',
  '@kit.NetworkKit': 'export const connection = globalThis.__personaDeviceTest.connection;',
  '@kit.TelephonyKit': 'export const call = globalThis.__personaDeviceTest.telephonyCall;',
  '@kit.BasicServicesKit': 'export const batteryInfo = globalThis.__personaDeviceTest.batteryInfo; export const deviceInfo = globalThis.__personaDeviceTest.deviceInfo; export const pasteboard = globalThis.__personaDeviceTest.pasteboard; export const systemDateTime = globalThis.__personaDeviceTest.systemDateTime; export const screenLock = globalThis.__personaDeviceTest.screenLock;'
};

native.phoneNotification = {
  SlotType: {SERVICE_INFORMATION: 2, SOCIAL_COMMUNICATION: 3},
  ContentType: {NOTIFICATION_CONTENT_BASIC_TEXT: 0},
  async isNotificationEnabled() { return native.alarmAllowed === true; },
  async publish(req) { native.notificationsPublished.push(req); }
};
native.phoneReminder = {
  ReminderType: {REMINDER_TYPE_TIMER: 0, REMINDER_TYPE_CALENDAR: 1, REMINDER_TYPE_ALARM: 2},
  async getAllValidReminders() { return Array.from(native.alarmRows || []); },
  async publishReminder(req) { const id = ++native.alarmNext; native.alarmRows.push({reminderId: id, reminderReq: req}); return id; },
  async cancelReminder(id) { native.alarmRows = native.alarmRows.filter((x) => x.reminderId !== id); }
};
native.abilityAccessCtrl = abilityAccessCtrl;
native.preferences = preferences;
native.dataSharePredicates = dataSharePredicates;
native.util = util;
native.contact = contact;
native.calendarManager = calendarManager;
native.pasteboard = pasteboard;
native.screenLock = screenLock;
native.fileIo = fileIo;
native.image = image;
native.healthStore = healthStore;
native.photoAccessHelper = photoAccessHelper;
native.site = site;
native.navi = navi;
native.petalMaps = petalMaps;
native.avSession = avSession;
native.telephonyCall = telephonyCall;
native.textRecognition = textRecognition;
native.textProcessing = textProcessing;
native.EntityType = EntityType;
native.wantAgent = wantAgent;
native.bundleManager = {
  BundleFlag: {GET_BUNDLE_INFO_DEFAULT: 0, GET_BUNDLE_INFO_WITH_APPLICATION: 1},
  getBundleInfoForSelfSync() { return {name: 'com.example.persona.harmony', versionName: 'test', versionCode: 1, appInfo: {debug: true}}; }
};
native.storageStatistics = {async getFreeSize() { return 0; }, async getTotalSize() { return 0; }};
native.i18n = {getSystemLocale() { return 'en-US'; }};
native.geoLocationManager = {};
native.connection = {
  NetBearType: {BEARER_WIFI: 1, BEARER_CELLULAR: 2, BEARER_ETHERNET: 3},
  async hasDefaultNet() { return false; }
};
native.systemDateTime = {getTimezoneSync() { return 'UTC'; }};
native.batteryInfo.BatteryChargeState = {ENABLE: 1, FULL: 2, DISABLE: 3};

class TestVoiceStream {
  constructor(path) { this.path = path; this.sent = []; this.binarySent = []; this.closed = false; }
  async connect(onText, onState, onBinary) {
    this.onText = onText;
    this.onState = onState;
    this.onBinary = onBinary;
    onState('ready');
  }
  send(text) { this.sent.push(JSON.parse(text)); return true; }
  sendBinary(data) { this.binarySent.push(copyBuffer(data)); return true; }
  close() {
    if (this.closed) return;
    this.closed = true;
    this.onState?.('closed');
  }
  emitText(frame) { this.onText?.(JSON.stringify(frame)); }
  emitState(state) { this.onState?.(state); }
  emitBinary(data) { this.onBinary?.(copyBuffer(data)); }
}

export class TestTransport {
  constructor(label = 'transport') { this.label = label; this.sent = []; this.streams = []; }
  send(text) { this.sent.push(JSON.parse(text)); return true; }
  sendBinary(data) { this.binarySent ||= []; this.binarySent.push(copyBuffer(data)); return true; }
  stream(path) {
    const stream = new TestVoiceStream(path);
    this.streams.push(stream);
    return stream;
  }
}

export function makeClient({manager = 'personal', rosterDefaultId = '', machine = 'machine-1', session = 'session-1'} = {}) {
  const state = {
    manager,
    rosterDefaultId,
    target: 'session:' + session,
    selected: {kind: 'session', id: session, session, machine, title: 'Session one'},
    transport: new TestTransport('app-' + manager)
  };
  const model = {
    connected: true,
    demo: false,
    rosterDefaultId,
    profile: {id: 'hub-1', manager, baseUrl: 'https://hub.example.com:8443/api?token=secret-must-not-leak'},
    selected: state.selected,
    machines: [],
    messages: [
      {role: 'user', text: 'Earlier question'},
      {role: 'assistant', text: 'Earlier response'}
    ],
    decision: undefined,
    isDetached() { return false; },
    setDeviceEvents(handler) { state.deviceEvent = handler; },
    scope() { return 'hub:' + state.manager; },
    target() { return state.target; },
    repo() {
      return {
        transport: state.transport,
        async call(path, method = 'GET', body = undefined, op = '', admit = undefined, completedAsAck = false, acknowledged = undefined, emptyRequest = false, messageRequestBytes = undefined, extraHeaders = undefined) {
          native.repositoryCalls.push({path, method, body, extraHeaders});
          if (path === '/api/v1/extensions') return native.extensionList;
          if (path.endsWith('/info')) return native.extensionInfo;
          return {ok: true};
        }
      };
    },
    isChat() { return true; },
    async refreshDecisions() { native.decisionRefreshes++; },
    watchDecisions(_visible) {},
    answerDecision() { native.decisionMutations++; },
    resolveDecision() { native.decisionMutations++; },
    suspendBackgroundTransport() {}
  };
  state.setTarget = (nextMachine, nextSession) => {
    state.target = 'session:' + nextSession;
    state.selected = {kind: 'session', id: nextSession, session: nextSession, machine: nextMachine, title: 'Selected ' + nextSession};
    model.selected = state.selected;
  };
  return {model, state};
}

registerHooks({
  resolve(specifier, context, next) {
    if (kitSources[specifier]) return {url: 'persona-device:' + specifier, shortCircuit: true};
    if (specifier === './ClientModel' &&
      (context.parentURL?.endsWith('/DeviceFeatures.ets') || context.parentURL?.endsWith('/ManagementModel.ets')))
      return {url: 'persona-device:client-model', shortCircuit: true};
    if (specifier === '../models/ClientModel' && context.parentURL?.endsWith('/NativeClipboardOffer.ets'))
      return {url: 'persona-device:client-model', shortCircuit: true};
    if (specifier === './Compatibility' && context.parentURL?.endsWith('/DeviceFeatures.ets'))
      return {url: 'persona-device:compatibility', shortCircuit: true};
    if (specifier.endsWith('/platform/HubTransport') &&
      (context.parentURL?.endsWith('/DeviceFeatures.ets') || context.parentURL?.endsWith('/ManagementModel.ets')))
      return {url: 'persona-device:hub-transport', shortCircuit: true};
    if (specifier.endsWith('.ets') || specifier.endsWith('.ts')) {
      return {url: new URL(specifier, context.parentURL).href, shortCircuit: true};
    }
    if ((context.parentURL?.endsWith('.ets') || context.parentURL?.endsWith('.ts')) && specifier.startsWith('.')) {
      const etsUrl = new URL(specifier + '.ets', context.parentURL);
      if (existsSync(etsUrl)) return {url: etsUrl.href, shortCircuit: true};
      const tsUrl = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(tsUrl)) return {url: tsUrl.href, shortCircuit: true};
      return {url: etsUrl.href, shortCircuit: true};
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('persona-device:@kit.')) return {format: 'module', source: kitSources[url.slice('persona-device:'.length)], shortCircuit: true};
    if (url === 'persona-device:client-model') return {format: 'module', source: 'export class ClientModel {}', shortCircuit: true};
    if (url === 'persona-device:compatibility') return {format: 'module', source: 'export function messageDisplay(text){return {text:String(text)}}', shortCircuit: true};
    if (url === 'persona-device:hub-transport') return {format: 'module', source: 'export class HubTransport {} export class HttpFailure extends Error {constructor(status,code){super(code);this.status=status;this.code=code}}', shortCircuit: true};
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return {format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true};
    }
    return next(url, context);
  }
});

export const permission = PERMISSIONS;
export async function waitFor(predicate, timeoutMs = 1500) {
  const deadline = Date.now() + timeoutMs;
  while (!predicate()) {
    if (Date.now() >= deadline) throw new Error('Timed out waiting for the device boundary state.');
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
}

export function pcm(size, value) {
  const data = new Uint8Array(size);
  data.fill(value);
  return data.buffer;
}
