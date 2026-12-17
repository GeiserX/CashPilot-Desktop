export namespace activity {
	
	export class IPGeoStatus {
	    present: boolean;
	    ageSeconds?: number;
	    rows?: number;
	
	    static createFrom(source: any = {}) {
	        return new IPGeoStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.present = source["present"];
	        this.ageSeconds = source["ageSeconds"];
	        this.rows = source["rows"];
	    }
	}

}

export namespace bgservice {
	
	export class Status {
	    installed: boolean;
	    running: boolean;
	    label: string;
	
	    static createFrom(source: any = {}) {
	        return new Status(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.installed = source["installed"];
	        this.running = source["running"];
	        this.label = source["label"];
	    }
	}

}

export namespace catalog {
	
	export class AddressRead {
	    command: string[];
	    pattern: string;
	
	    static createFrom(source: any = {}) {
	        return new AddressRead(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.command = source["command"];
	        this.pattern = source["pattern"];
	    }
	}
	export class Cashout {
	    method: string;
	    dashboardUrl: string;
	    minAmount: number;
	    minAfterFirst?: number;
	    minExclusive?: boolean;
	    currency: string;
	    preferPayoutCurrency?: boolean;
	    notes: string;
	
	    static createFrom(source: any = {}) {
	        return new Cashout(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.method = source["method"];
	        this.dashboardUrl = source["dashboardUrl"];
	        this.minAmount = source["minAmount"];
	        this.minAfterFirst = source["minAfterFirst"];
	        this.minExclusive = source["minExclusive"];
	        this.currency = source["currency"];
	        this.preferPayoutCurrency = source["preferPayoutCurrency"];
	        this.notes = source["notes"];
	    }
	}
	export class NodeRead {
	    command: string[];
	    node: string;
	    balance: string;
	    lifetime: string;
	    settledNet?: string;
	    settledFees?: string;
	
	    static createFrom(source: any = {}) {
	        return new NodeRead(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.command = source["command"];
	        this.node = source["node"];
	        this.balance = source["balance"];
	        this.lifetime = source["lifetime"];
	        this.settledNet = source["settledNet"];
	        this.settledFees = source["settledFees"];
	    }
	}
	export class CollectorMetadata {
	    accrual?: string;
	    type: string;
	    notes: string;
	    credentialHint: string;
	    perNodeEarnings: boolean;
	    quietDays: number;
	    nodeRead?: NodeRead;
	
	    static createFrom(source: any = {}) {
	        return new CollectorMetadata(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.accrual = source["accrual"];
	        this.type = source["type"];
	        this.notes = source["notes"];
	        this.credentialHint = source["credentialHint"];
	        this.perNodeEarnings = source["perNodeEarnings"];
	        this.quietDays = source["quietDays"];
	        this.nodeRead = this.convertValues(source["nodeRead"], NodeRead);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class CriticalVolume {
	    target: string;
	    holds: string;
	
	    static createFrom(source: any = {}) {
	        return new CriticalVolume(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.target = source["target"];
	        this.holds = source["holds"];
	    }
	}
	export class DeviceLink {
	    idEnv: string;
	    url: string;
	    steps: string;
	    idShape?: string;
	    idShapeUnique?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new DeviceLink(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.idEnv = source["idEnv"];
	        this.url = source["url"];
	        this.steps = source["steps"];
	        this.idShape = source["idShape"];
	        this.idShapeUnique = source["idShapeUnique"];
	    }
	}
	export class Disclosure {
	    sells: string;
	    thirdPartyTraffic: string;
	    dataCollected: string;
	    ispRisk: string;
	    accountRules: string;
	
	    static createFrom(source: any = {}) {
	        return new Disclosure(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.sells = source["sells"];
	        this.thirdPartyTraffic = source["thirdPartyTraffic"];
	        this.dataCollected = source["dataCollected"];
	        this.ispRisk = source["ispRisk"];
	        this.accountRules = source["accountRules"];
	    }
	}
	export class ResourceLimits {
	    memLimit: string;
	    memReservation: string;
	    oomScoreAdj?: number;
	    cpuShares: number;
	
	    static createFrom(source: any = {}) {
	        return new ResourceLimits(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.memLimit = source["memLimit"];
	        this.memReservation = source["memReservation"];
	        this.oomScoreAdj = source["oomScoreAdj"];
	        this.cpuShares = source["cpuShares"];
	    }
	}
	export class TrafficStall {
	    share?: number;
	    peerMinMbPerHour?: number;
	    hours?: number;
	
	    static createFrom(source: any = {}) {
	        return new TrafficStall(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.share = source["share"];
	        this.peerMinMbPerHour = source["peerMinMbPerHour"];
	        this.hours = source["hours"];
	    }
	}
	export class HealthSignal {
	    pattern: string;
	    means: string;
	    state: string;
	    unless?: string;
	    windowHours?: number;
	    minMatches?: number;
	    restart?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new HealthSignal(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.pattern = source["pattern"];
	        this.means = source["means"];
	        this.state = source["state"];
	        this.unless = source["unless"];
	        this.windowHours = source["windowHours"];
	        this.minMatches = source["minMatches"];
	        this.restart = source["restart"];
	    }
	}
	export class NodeFirewall {
	    flag: string;
	    chain: string;
	    blackhole: string;
	
	    static createFrom(source: any = {}) {
	        return new NodeFirewall(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.flag = source["flag"];
	        this.chain = source["chain"];
	        this.blackhole = source["blackhole"];
	    }
	}
	export class UDPPortRange {
	    env: string;
	    maxPorts?: number;
	
	    static createFrom(source: any = {}) {
	        return new UDPPortRange(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.env = source["env"];
	        this.maxPorts = source["maxPorts"];
	    }
	}
	export class UIPort {
	    env: string;
	    port: number;
	
	    static createFrom(source: any = {}) {
	        return new UIPort(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.env = source["env"];
	        this.port = source["port"];
	    }
	}
	export class SeedFile {
	    path: string;
	    key: string;
	    words: number;
	    generate: string[];
	    phrasePattern: string;
	    addressPattern: string;
	
	    static createFrom(source: any = {}) {
	        return new SeedFile(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.key = source["key"];
	        this.words = source["words"];
	        this.generate = source["generate"];
	        this.phrasePattern = source["phrasePattern"];
	        this.addressPattern = source["addressPattern"];
	    }
	}
	export class EnvVar {
	    key: string;
	    label: string;
	    required: boolean;
	    secret: boolean;
	    description: string;
	    default: string;
	    pattern?: string;
	    portRange?: boolean;
	    perDevice?: boolean;
	    identifier?: boolean;
	    seedFile?: SeedFile;
	
	    static createFrom(source: any = {}) {
	        return new EnvVar(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.label = source["label"];
	        this.required = source["required"];
	        this.secret = source["secret"];
	        this.description = source["description"];
	        this.default = source["default"];
	        this.pattern = source["pattern"];
	        this.portRange = source["portRange"];
	        this.perDevice = source["perDevice"];
	        this.identifier = source["identifier"];
	        this.seedFile = this.convertValues(source["seedFile"], SeedFile);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class DockerConfig {
	    image: string;
	    tag: string;
	    imageByArch: Record<string, string>;
	    official?: boolean;
	    serialDevices?: boolean;
	    platforms: string[];
	    env: EnvVar[];
	    ports: string[];
	    volumes: string[];
	    criticalVolumes: CriticalVolume[];
	    command: string;
	    entrypoint: string[];
	    init?: boolean;
	    secretsInFile?: boolean;
	    networkMode: string;
	    runtime: string;
	    runtimeReason?: string;
	    uiPort?: UIPort;
	    udpPortRange?: UDPPortRange;
	    fenceGated: boolean;
	    nodeFirewall: NodeFirewall;
	    capAdd: string[];
	    devices: string[];
	    healthSignals: HealthSignal[];
	    healthProbe?: Record<string, any>;
	    trafficStall?: TrafficStall;
	    advertisedAddressEnv: string;
	    privileged: boolean;
	    stopTimeout: number;
	    resources: ResourceLimits;
	    setup: string;
	    notes: string;
	
	    static createFrom(source: any = {}) {
	        return new DockerConfig(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.image = source["image"];
	        this.tag = source["tag"];
	        this.imageByArch = source["imageByArch"];
	        this.official = source["official"];
	        this.serialDevices = source["serialDevices"];
	        this.platforms = source["platforms"];
	        this.env = this.convertValues(source["env"], EnvVar);
	        this.ports = source["ports"];
	        this.volumes = source["volumes"];
	        this.criticalVolumes = this.convertValues(source["criticalVolumes"], CriticalVolume);
	        this.command = source["command"];
	        this.entrypoint = source["entrypoint"];
	        this.init = source["init"];
	        this.secretsInFile = source["secretsInFile"];
	        this.networkMode = source["networkMode"];
	        this.runtime = source["runtime"];
	        this.runtimeReason = source["runtimeReason"];
	        this.uiPort = this.convertValues(source["uiPort"], UIPort);
	        this.udpPortRange = this.convertValues(source["udpPortRange"], UDPPortRange);
	        this.fenceGated = source["fenceGated"];
	        this.nodeFirewall = this.convertValues(source["nodeFirewall"], NodeFirewall);
	        this.capAdd = source["capAdd"];
	        this.devices = source["devices"];
	        this.healthSignals = this.convertValues(source["healthSignals"], HealthSignal);
	        this.healthProbe = source["healthProbe"];
	        this.trafficStall = this.convertValues(source["trafficStall"], TrafficStall);
	        this.advertisedAddressEnv = source["advertisedAddressEnv"];
	        this.privileged = source["privileged"];
	        this.stopTimeout = source["stopTimeout"];
	        this.resources = this.convertValues(source["resources"], ResourceLimits);
	        this.setup = source["setup"];
	        this.notes = source["notes"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class EarningsEstimate {
	    monthlyLow: number;
	    monthlyHigh: number;
	    currency: string;
	    per: string;
	    notes: string;
	
	    static createFrom(source: any = {}) {
	        return new EarningsEstimate(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.monthlyLow = source["monthlyLow"];
	        this.monthlyHigh = source["monthlyHigh"];
	        this.currency = source["currency"];
	        this.per = source["per"];
	        this.notes = source["notes"];
	    }
	}
	
	export class GPU {
	    vendor: string;
	    count?: any;
	    rocm?: any;
	
	    static createFrom(source: any = {}) {
	        return new GPU(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.vendor = source["vendor"];
	        this.count = source["count"];
	        this.rocm = source["rocm"];
	    }
	}
	export class GuestMarker {
	    file?: string;
	    key?: string;
	    logWords?: string;
	    process?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new GuestMarker(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.file = source["file"];
	        this.key = source["key"];
	        this.logWords = source["logWords"];
	        this.process = source["process"];
	    }
	}
	export class GuestMacOS {
	    app: string;
	    process: string;
	    teamId: string;
	    download: string;
	    sha256?: string;
	    version?: string;
	    rosetta?: boolean;
	    signin: string;
	    signedIn: GuestMarker;
	    note?: string;
	
	    static createFrom(source: any = {}) {
	        return new GuestMacOS(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.app = source["app"];
	        this.process = source["process"];
	        this.teamId = source["teamId"];
	        this.download = source["download"];
	        this.sha256 = source["sha256"];
	        this.version = source["version"];
	        this.rosetta = source["rosetta"];
	        this.signin = source["signin"];
	        this.signedIn = this.convertValues(source["signedIn"], GuestMarker);
	        this.note = source["note"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class GuestWindows {
	    process: string;
	    publisher: string;
	    downloadPage: string;
	    signin: string;
	
	    static createFrom(source: any = {}) {
	        return new GuestWindows(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.process = source["process"];
	        this.publisher = source["publisher"];
	        this.downloadPage = source["downloadPage"];
	        this.signin = source["signin"];
	    }
	}
	export class GuestConfig {
	    windows?: GuestWindows;
	    macos?: GuestMacOS;
	    refused?: string;
	
	    static createFrom(source: any = {}) {
	        return new GuestConfig(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.windows = this.convertValues(source["windows"], GuestWindows);
	        this.macos = this.convertValues(source["macos"], GuestMacOS);
	        this.refused = source["refused"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	
	
	export class Mining {
	    devFeePercent?: number;
	    devFeeSource: string;
	    poolFeeNote: string;
	
	    static createFrom(source: any = {}) {
	        return new Mining(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.devFeePercent = source["devFeePercent"];
	        this.devFeeSource = source["devFeeSource"];
	        this.poolFeeNote = source["poolFeeNote"];
	    }
	}
	export class NativeBinary {
	    os: string;
	    arch: string;
	    url: string;
	    sha256: string;
	    archive: string;
	    bin: string;
	    args?: string;
	    firewallBlock?: string[];
	
	    static createFrom(source: any = {}) {
	        return new NativeBinary(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.os = source["os"];
	        this.arch = source["arch"];
	        this.url = source["url"];
	        this.sha256 = source["sha256"];
	        this.archive = source["archive"];
	        this.bin = source["bin"];
	        this.args = source["args"];
	        this.firewallBlock = source["firewallBlock"];
	    }
	}
	export class NativeConfig {
	    binaries: NativeBinary[];
	    command: string;
	    env: EnvVar[];
	
	    static createFrom(source: any = {}) {
	        return new NativeConfig(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.binaries = this.convertValues(source["binaries"], NativeBinary);
	        this.command = source["command"];
	        this.env = this.convertValues(source["env"], EnvVar);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	export class ObligationWhen {
	    date?: string;
	    every?: string;
	    on?: number;
	    dueDays?: number;
	    since?: string;
	    days?: number;
	
	    static createFrom(source: any = {}) {
	        return new ObligationWhen(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.date = source["date"];
	        this.every = source["every"];
	        this.on = source["on"];
	        this.dueDays = source["dueDays"];
	        this.since = source["since"];
	        this.days = source["days"];
	    }
	}
	export class Obligation {
	    id: string;
	    action: string;
	    title: string;
	    loss: string;
	    how?: string;
	    url?: string;
	    when: ObligationWhen;
	    warnDays?: number[];
	    source: string;
	    checked: string;
	
	    static createFrom(source: any = {}) {
	        return new Obligation(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.action = source["action"];
	        this.title = source["title"];
	        this.loss = source["loss"];
	        this.how = source["how"];
	        this.url = source["url"];
	        this.when = this.convertValues(source["when"], ObligationWhen);
	        this.warnDays = source["warnDays"];
	        this.source = source["source"];
	        this.checked = source["checked"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class Payment {
	    methods: string[];
	    cryptoToken: string;
	    minimumPayout: string;
	    currency: string;
	    frequency: string;
	
	    static createFrom(source: any = {}) {
	        return new Payment(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.methods = source["methods"];
	        this.cryptoToken = source["cryptoToken"];
	        this.minimumPayout = source["minimumPayout"];
	        this.currency = source["currency"];
	        this.frequency = source["frequency"];
	    }
	}
	export class Payout {
	    model: string;
	    chain: string;
	    addressEnv: string;
	    addressSource: string;
	    addressRead?: AddressRead;
	    notes: string;
	
	    static createFrom(source: any = {}) {
	        return new Payout(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.model = source["model"];
	        this.chain = source["chain"];
	        this.addressEnv = source["addressEnv"];
	        this.addressSource = source["addressSource"];
	        this.addressRead = this.convertValues(source["addressRead"], AddressRead);
	        this.notes = source["notes"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ProxyProhibited {
	    source: string;
	
	    static createFrom(source: any = {}) {
	        return new ProxyProhibited(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.source = source["source"];
	    }
	}
	export class RatingCap {
	    key: string;
	    maxGrade: string;
	    reason: string;
	
	    static createFrom(source: any = {}) {
	        return new RatingCap(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.maxGrade = source["maxGrade"];
	        this.reason = source["reason"];
	    }
	}
	export class RatingItem {
	    text: string;
	    criterion: string;
	    kind: string;
	    source: string;
	    checkedOn: string;
	
	    static createFrom(source: any = {}) {
	        return new RatingItem(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.text = source["text"];
	        this.criterion = source["criterion"];
	        this.kind = source["kind"];
	        this.source = source["source"];
	        this.checkedOn = source["checkedOn"];
	    }
	}
	export class RatingVerdict {
	    key: string;
	    title: string;
	    verdict: string;
	
	    static createFrom(source: any = {}) {
	        return new RatingVerdict(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.title = source["title"];
	        this.verdict = source["verdict"];
	    }
	}
	export class RatingResult {
	    rated: boolean;
	    grade: string;
	    bandGrade: string;
	    score: number;
	    max: number;
	    percent: number;
	    caps: RatingCap[];
	    unknownCount: number;
	    thinEvidence: boolean;
	    reviewedOn: string;
	    verdicts: RatingVerdict[];
	    notes: Record<string, string>;
	    cons: RatingItem[];
	    pros: RatingItem[];
	    topCons: RatingItem[];
	    summary: string;
	
	    static createFrom(source: any = {}) {
	        return new RatingResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.rated = source["rated"];
	        this.grade = source["grade"];
	        this.bandGrade = source["bandGrade"];
	        this.score = source["score"];
	        this.max = source["max"];
	        this.percent = source["percent"];
	        this.caps = this.convertValues(source["caps"], RatingCap);
	        this.unknownCount = source["unknownCount"];
	        this.thinEvidence = source["thinEvidence"];
	        this.reviewedOn = source["reviewedOn"];
	        this.verdicts = this.convertValues(source["verdicts"], RatingVerdict);
	        this.notes = source["notes"];
	        this.cons = this.convertValues(source["cons"], RatingItem);
	        this.pros = this.convertValues(source["pros"], RatingItem);
	        this.topCons = this.convertValues(source["topCons"], RatingItem);
	        this.summary = source["summary"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class ReferralBonus {
	    referrer: string;
	    referee: string;
	
	    static createFrom(source: any = {}) {
	        return new ReferralBonus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.referrer = source["referrer"];
	        this.referee = source["referee"];
	    }
	}
	export class Referral {
	    signupUrl: string;
	    code: string;
	    codeEntry: string;
	    program?: boolean;
	    bonus: ReferralBonus;
	    account?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Referral(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.signupUrl = source["signupUrl"];
	        this.code = source["code"];
	        this.codeEntry = source["codeEntry"];
	        this.program = source["program"];
	        this.bonus = this.convertValues(source["bonus"], ReferralBonus);
	        this.account = source["account"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class Requirements {
	    residentialIp: boolean;
	    vpsIp: boolean;
	    devicesPerAccount: number;
	    devicesPerIp?: number;
	    minBandwidth: string;
	    gpu: boolean;
	    minStorage: string;
	    containerProhibited: boolean;
	    proxyProhibited?: ProxyProhibited;
	    proxyRisk?: ProxyProhibited;
	    note: string;
	    noteColumn: string;
	
	    static createFrom(source: any = {}) {
	        return new Requirements(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.residentialIp = source["residentialIp"];
	        this.vpsIp = source["vpsIp"];
	        this.devicesPerAccount = source["devicesPerAccount"];
	        this.devicesPerIp = source["devicesPerIp"];
	        this.minBandwidth = source["minBandwidth"];
	        this.gpu = source["gpu"];
	        this.minStorage = source["minStorage"];
	        this.containerProhibited = source["containerProhibited"];
	        this.proxyProhibited = this.convertValues(source["proxyProhibited"], ProxyProhibited);
	        this.proxyRisk = this.convertValues(source["proxyRisk"], ProxyProhibited);
	        this.note = source["note"];
	        this.noteColumn = source["noteColumn"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	export class Service {
	    name: string;
	    slug: string;
	    category: string;
	    status: string;
	    priority: number;
	    website: string;
	    supportUrl: string;
	    description: string;
	    shortDescription: string;
	    referral: Referral;
	    docker: DockerConfig;
	    native: NativeConfig;
	    requirements: Requirements;
	    payment: Payment;
	    earnings: EarningsEstimate;
	    cashout: Cashout;
	    platforms: string[];
	    collector: CollectorMetadata;
	    payout: Payout;
	    disclosure: Disclosure;
	    mining?: Mining;
	    deviceLink?: DeviceLink;
	    resurrectionChecked: string;
	    payoutUnverified: boolean;
	    campaignEnds?: string;
	    ratingResult?: RatingResult;
	    sourcePath: string;
	    manualOnly: boolean;
	    custom: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Service(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.slug = source["slug"];
	        this.category = source["category"];
	        this.status = source["status"];
	        this.priority = source["priority"];
	        this.website = source["website"];
	        this.supportUrl = source["supportUrl"];
	        this.description = source["description"];
	        this.shortDescription = source["shortDescription"];
	        this.referral = this.convertValues(source["referral"], Referral);
	        this.docker = this.convertValues(source["docker"], DockerConfig);
	        this.native = this.convertValues(source["native"], NativeConfig);
	        this.requirements = this.convertValues(source["requirements"], Requirements);
	        this.payment = this.convertValues(source["payment"], Payment);
	        this.earnings = this.convertValues(source["earnings"], EarningsEstimate);
	        this.cashout = this.convertValues(source["cashout"], Cashout);
	        this.platforms = source["platforms"];
	        this.collector = this.convertValues(source["collector"], CollectorMetadata);
	        this.payout = this.convertValues(source["payout"], Payout);
	        this.disclosure = this.convertValues(source["disclosure"], Disclosure);
	        this.mining = this.convertValues(source["mining"], Mining);
	        this.deviceLink = this.convertValues(source["deviceLink"], DeviceLink);
	        this.resurrectionChecked = source["resurrectionChecked"];
	        this.payoutUnverified = source["payoutUnverified"];
	        this.campaignEnds = source["campaignEnds"];
	        this.ratingResult = this.convertValues(source["ratingResult"], RatingResult);
	        this.sourcePath = source["sourcePath"];
	        this.manualOnly = source["manualOnly"];
	        this.custom = source["custom"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	

}

export namespace collectors {
	
	export class CheckResult {
	    outcome: string;
	    retryAfter?: number;
	
	    static createFrom(source: any = {}) {
	        return new CheckResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.outcome = source["outcome"];
	        this.retryAfter = source["retryAfter"];
	    }
	}
	export class Field {
	    key: string;
	    label: string;
	    description: string;
	    secret?: boolean;
	    required?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Field(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.label = source["label"];
	        this.description = source["description"];
	        this.secret = source["secret"];
	        this.required = source["required"];
	    }
	}

}

export namespace config {
	
	export class ImageUpdates {
	    mode: string;
	    hour: number;
	    services?: Record<string, string>;
	    offer?: boolean;
	    lastRun?: string;
	
	    static createFrom(source: any = {}) {
	        return new ImageUpdates(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.mode = source["mode"];
	        this.hour = source["hour"];
	        this.services = source["services"];
	        this.offer = source["offer"];
	        this.lastRun = source["lastRun"];
	    }
	}
	export class SetupJournal {
	    flow: string;
	    step: string;
	    bootTimeBefore: string;
	    exePath: string;
	    attempts: number;
	    finish?: string;
	
	    static createFrom(source: any = {}) {
	        return new SetupJournal(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.flow = source["flow"];
	        this.step = source["step"];
	        this.bootTimeBefore = source["bootTimeBefore"];
	        this.exePath = source["exePath"];
	        this.attempts = source["attempts"];
	        this.finish = source["finish"];
	    }
	}
	export class SessionConsent {
	    textVersion: string;
	    // Go type: time
	    acceptedAt: any;
	
	    static createFrom(source: any = {}) {
	        return new SessionConsent(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.textVersion = source["textVersion"];
	        this.acceptedAt = this.convertValues(source["acceptedAt"], null);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class UpdateCheck {
	    lastCheck?: string;
	    latest?: string;
	    url?: string;
	    dismissed?: string;
	
	    static createFrom(source: any = {}) {
	        return new UpdateCheck(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.lastCheck = source["lastCheck"];
	        this.latest = source["latest"];
	        this.url = source["url"];
	        this.dismissed = source["dismissed"];
	    }
	}
	export class AppConfig {
	    firstRunComplete: boolean;
	    displayCurrency: string;
	    runtimeProvider: string;
	    autoUpdate: boolean;
	    hostnamePrefix: string;
	    collectIntervalMinutes: number;
	    retentionDays: number;
	    timezone: string;
	    fleetApiKey?: string;
	    fleetBindAddress: string;
	    fleetPort: number;
	    metricsEnabled: boolean;
	    fleetServerEnabled: boolean;
	    upstreamUrl?: string;
	    miners?: string;
	    upstreamIntervalMinutes?: number;
	    upstreamHistoryPushedTo?: string;
	    driftWarningsOff?: boolean;
	    driftIgnored?: Record<string, string>;
	    updateCheckOff?: boolean;
	    updateCheck?: UpdateCheck;
	    isolation?: string;
	    isolationOn?: boolean;
	    activityEnabled?: boolean;
	    sessionConsent?: Record<string, SessionConsent>;
	    mode?: string;
	    setupJournal?: SetupJournal;
	    language?: string;
	    serverCommandsOff?: boolean;
	    serverCommandsChosen?: boolean;
	    pairingRevision?: string;
	    imageUpdates?: ImageUpdates;
	
	    static createFrom(source: any = {}) {
	        return new AppConfig(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.firstRunComplete = source["firstRunComplete"];
	        this.displayCurrency = source["displayCurrency"];
	        this.runtimeProvider = source["runtimeProvider"];
	        this.autoUpdate = source["autoUpdate"];
	        this.hostnamePrefix = source["hostnamePrefix"];
	        this.collectIntervalMinutes = source["collectIntervalMinutes"];
	        this.retentionDays = source["retentionDays"];
	        this.timezone = source["timezone"];
	        this.fleetApiKey = source["fleetApiKey"];
	        this.fleetBindAddress = source["fleetBindAddress"];
	        this.fleetPort = source["fleetPort"];
	        this.metricsEnabled = source["metricsEnabled"];
	        this.fleetServerEnabled = source["fleetServerEnabled"];
	        this.upstreamUrl = source["upstreamUrl"];
	        this.miners = source["miners"];
	        this.upstreamIntervalMinutes = source["upstreamIntervalMinutes"];
	        this.upstreamHistoryPushedTo = source["upstreamHistoryPushedTo"];
	        this.driftWarningsOff = source["driftWarningsOff"];
	        this.driftIgnored = source["driftIgnored"];
	        this.updateCheckOff = source["updateCheckOff"];
	        this.updateCheck = this.convertValues(source["updateCheck"], UpdateCheck);
	        this.isolation = source["isolation"];
	        this.isolationOn = source["isolationOn"];
	        this.activityEnabled = source["activityEnabled"];
	        this.sessionConsent = this.convertValues(source["sessionConsent"], SessionConsent, true);
	        this.mode = source["mode"];
	        this.setupJournal = this.convertValues(source["setupJournal"], SetupJournal);
	        this.language = source["language"];
	        this.serverCommandsOff = source["serverCommandsOff"];
	        this.serverCommandsChosen = source["serverCommandsChosen"];
	        this.pairingRevision = source["pairingRevision"];
	        this.imageUpdates = this.convertValues(source["imageUpdates"], ImageUpdates);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	

}

export namespace health {
	
	export class Report {
	    slug: string;
	    state: string;
	    reasons: string[];
	
	    static createFrom(source: any = {}) {
	        return new Report(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.state = source["state"];
	        this.reasons = source["reasons"];
	    }
	}

}

export namespace i18n {
	
	export class Language {
	    code: string;
	    name: string;
	
	    static createFrom(source: any = {}) {
	        return new Language(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.code = source["code"];
	        this.name = source["name"];
	    }
	}

}

export namespace importers {
	
	export class Existing {
	    configured: boolean;
	    deployed: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Existing(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.configured = source["configured"];
	        this.deployed = source["deployed"];
	    }
	}
	export class Field {
	    key: string;
	    label: string;
	    secret: boolean;
	    required: boolean;
	    state: string;
	    pattern: string;
	    value?: string;
	
	    static createFrom(source: any = {}) {
	        return new Field(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.label = source["label"];
	        this.secret = source["secret"];
	        this.required = source["required"];
	        this.state = source["state"];
	        this.pattern = source["pattern"];
	        this.value = source["value"];
	    }
	}
	export class File {
	    name: string;
	    content: string;
	
	    static createFrom(source: any = {}) {
	        return new File(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.content = source["content"];
	    }
	}
	export class Skipped {
	    key: string;
	    reason: string;
	
	    static createFrom(source: any = {}) {
	        return new Skipped(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.reason = source["reason"];
	    }
	}
	export class Row {
	    slug: string;
	    name: string;
	    app: string;
	    selected: boolean;
	    offInSource: boolean;
	    state: string;
	    reason: string;
	    fields: Field[];
	    existing: Existing;
	
	    static createFrom(source: any = {}) {
	        return new Row(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.name = source["name"];
	        this.app = source["app"];
	        this.selected = source["selected"];
	        this.offInSource = source["offInSource"];
	        this.state = source["state"];
	        this.reason = source["reason"];
	        this.fields = this.convertValues(source["fields"], Field);
	        this.existing = this.convertValues(source["existing"], Existing);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Preview {
	    source: string;
	    sourceName: string;
	    rows: Row[];
	    notImported: Skipped[];
	    notices: string[];
	
	    static createFrom(source: any = {}) {
	        return new Preview(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.source = source["source"];
	        this.sourceName = source["sourceName"];
	        this.rows = this.convertValues(source["rows"], Row);
	        this.notImported = this.convertValues(source["notImported"], Skipped);
	        this.notices = source["notices"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	

}

export namespace main {
	
	export class ActivityTop {
	    value: string;
	    sightings: number;
	
	    static createFrom(source: any = {}) {
	        return new ActivityTop(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.value = source["value"];
	        this.sightings = source["sightings"];
	    }
	}
	export class ActivityDetail {
	    container: string;
	    ports: ActivityTop[];
	    asn: ActivityTop[];
	    cc: ActivityTop[];
	    classes: ActivityTop[];
	    raw: store.ActivityRawRow[];
	    rawHours: number;
	
	    static createFrom(source: any = {}) {
	        return new ActivityDetail(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.container = source["container"];
	        this.ports = this.convertValues(source["ports"], ActivityTop);
	        this.asn = this.convertValues(source["asn"], ActivityTop);
	        this.cc = this.convertValues(source["cc"], ActivityTop);
	        this.classes = this.convertValues(source["classes"], ActivityTop);
	        this.raw = this.convertValues(source["raw"], store.ActivityRawRow);
	        this.rawHours = source["rawHours"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ActivityRow {
	    container: string;
	    status: string;
	    reason: string;
	    members: string[];
	    networkMode: string;
	    listenPorts: number[];
	    lastWindow: number;
	    estMax?: number;
	    remotesTotal?: number;
	    truncated: boolean;
	    opensLast?: number;
	    attemptFailsLast?: number;
	    series: store.ActivityPoint[];
	    topPorts: ActivityTop[];
	    topAsn: ActivityTop[];
	    topCc: ActivityTop[];
	    classes: Record<string, number>;
	    dirs: Record<string, number>;
	    alerts: number;
	
	    static createFrom(source: any = {}) {
	        return new ActivityRow(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.container = source["container"];
	        this.status = source["status"];
	        this.reason = source["reason"];
	        this.members = source["members"];
	        this.networkMode = source["networkMode"];
	        this.listenPorts = source["listenPorts"];
	        this.lastWindow = source["lastWindow"];
	        this.estMax = source["estMax"];
	        this.remotesTotal = source["remotesTotal"];
	        this.truncated = source["truncated"];
	        this.opensLast = source["opensLast"];
	        this.attemptFailsLast = source["attemptFailsLast"];
	        this.series = this.convertValues(source["series"], store.ActivityPoint);
	        this.topPorts = this.convertValues(source["topPorts"], ActivityTop);
	        this.topAsn = this.convertValues(source["topAsn"], ActivityTop);
	        this.topCc = this.convertValues(source["topCc"], ActivityTop);
	        this.classes = source["classes"];
	        this.dirs = source["dirs"];
	        this.alerts = source["alerts"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class activityRound {
	    at: number;
	    workerStatus: string;
	    leftoverProbes: string[];
	
	    static createFrom(source: any = {}) {
	        return new activityRound(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.at = source["at"];
	        this.workerStatus = source["workerStatus"];
	        this.leftoverProbes = source["leftoverProbes"];
	    }
	}
	export class ActivityView {
	    enabled: boolean;
	    days: number;
	    rawHours: number;
	    lastWindow: number;
	    round: activityRound;
	    networks: activity.IPGeoStatus;
	    networksEnabled: boolean;
	    containers: ActivityRow[];
	    alerts: store.ActivityAlert[];
	
	    static createFrom(source: any = {}) {
	        return new ActivityView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.days = source["days"];
	        this.rawHours = source["rawHours"];
	        this.lastWindow = source["lastWindow"];
	        this.round = this.convertValues(source["round"], activityRound);
	        this.networks = this.convertValues(source["networks"], activity.IPGeoStatus);
	        this.networksEnabled = source["networksEnabled"];
	        this.containers = this.convertValues(source["containers"], ActivityRow);
	        this.alerts = this.convertValues(source["alerts"], store.ActivityAlert);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ReleaseNotice {
	    version: string;
	    url: string;
	
	    static createFrom(source: any = {}) {
	        return new ReleaseNotice(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.version = source["version"];
	        this.url = source["url"];
	    }
	}
	export class WorkerTarget {
	    id: number;
	    name: string;
	    online: boolean;
	    reason: string;
	    services: string[];
	
	    static createFrom(source: any = {}) {
	        return new WorkerTarget(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.online = source["online"];
	        this.reason = source["reason"];
	        this.services = source["services"];
	    }
	}
	export class StallAlert {
	    slug: string;
	    service: string;
	    container: string;
	    copy: number;
	    proxyId: number;
	    since: number;
	    hours: number;
	    message: string;
	
	    static createFrom(source: any = {}) {
	        return new StallAlert(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.service = source["service"];
	        this.container = source["container"];
	        this.copy = source["copy"];
	        this.proxyId = source["proxyId"];
	        this.since = source["since"];
	        this.hours = source["hours"];
	        this.message = source["message"];
	    }
	}
	export class RemindersView {
	    joined: boolean;
	    serverUrl: string;
	    unknown: boolean;
	    items: obligations.Item[];
	    muted: obligations.Muted[];
	
	    static createFrom(source: any = {}) {
	        return new RemindersView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.joined = source["joined"];
	        this.serverUrl = source["serverUrl"];
	        this.unknown = source["unknown"];
	        this.items = this.convertValues(source["items"], obligations.Item);
	        this.muted = this.convertValues(source["muted"], obligations.Muted);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class RouteProxy {
	    id: number;
	    name: string;
	    exitIp: string;
	    country: string;
	
	    static createFrom(source: any = {}) {
	        return new RouteProxy(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.exitIp = source["exitIp"];
	        this.country = source["country"];
	    }
	}
	export class RouteState {
	    proxies: RouteProxy[];
	    refusals: Record<string, string>;
	    needs: Record<string, Array<string>>;
	    udp: Record<string, boolean>;
	    recorded: Record<string, number>;
	    running: Record<string, number>;
	    proxiedOnly: boolean;
	
	    static createFrom(source: any = {}) {
	        return new RouteState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.proxies = this.convertValues(source["proxies"], RouteProxy);
	        this.refusals = source["refusals"];
	        this.needs = source["needs"];
	        this.udp = source["udp"];
	        this.recorded = source["recorded"];
	        this.running = source["running"];
	        this.proxiedOnly = source["proxiedOnly"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ServerCommand {
	    at: string;
	    action: string;
	    slug: string;
	    ok: boolean;
	    detail: string;
	
	    static createFrom(source: any = {}) {
	        return new ServerCommand(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.at = source["at"];
	        this.action = source["action"];
	        this.slug = source["slug"];
	        this.ok = source["ok"];
	        this.detail = source["detail"];
	    }
	}
	export class ServerCommandsState {
	    server: string;
	    on: boolean;
	    listening: boolean;
	    url: string;
	    problem: string;
	    firewallNeeded: boolean;
	    firewallRule: boolean;
	    firewallStatus: string;
	    opens: string;
	    last?: ServerCommand;
	    serverTooOld: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ServerCommandsState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.server = source["server"];
	        this.on = source["on"];
	        this.listening = source["listening"];
	        this.url = source["url"];
	        this.problem = source["problem"];
	        this.firewallNeeded = source["firewallNeeded"];
	        this.firewallRule = source["firewallRule"];
	        this.firewallStatus = source["firewallStatus"];
	        this.opens = source["opens"];
	        this.last = this.convertValues(source["last"], ServerCommand);
	        this.serverTooOld = source["serverTooOld"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class PairingStatus {
	    serverUrl: string;
	    lastHeartbeat: string;
	    lastAttempt: string;
	    lastError: string;
	    errorCode: string;
	
	    static createFrom(source: any = {}) {
	        return new PairingStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.serverUrl = source["serverUrl"];
	        this.lastHeartbeat = source["lastHeartbeat"];
	        this.lastAttempt = source["lastAttempt"];
	        this.lastError = source["lastError"];
	        this.errorCode = source["errorCode"];
	    }
	}
	export class FleetViewPlatform {
	    slug: string;
	    usd?: number;
	    shared: boolean;
	
	    static createFrom(source: any = {}) {
	        return new FleetViewPlatform(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.usd = source["usd"];
	        this.shared = source["shared"];
	    }
	}
	export class FleetView {
	    serverUrl: string;
	    reportedAt: string;
	    windowDays: number;
	    currency: string;
	    platforms: FleetViewPlatform[];
	    totalUsd?: number;
	    withoutReadings: string[];
	
	    static createFrom(source: any = {}) {
	        return new FleetView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.serverUrl = source["serverUrl"];
	        this.reportedAt = source["reportedAt"];
	        this.windowDays = source["windowDays"];
	        this.currency = source["currency"];
	        this.platforms = this.convertValues(source["platforms"], FleetViewPlatform);
	        this.totalUsd = source["totalUsd"];
	        this.withoutReadings = source["withoutReadings"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class DailyPoint {
	    day: string;
	    amount: number;
	
	    static createFrom(source: any = {}) {
	        return new DailyPoint(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.day = source["day"];
	        this.amount = source["amount"];
	    }
	}
	export class PointsBalance {
	    platform: string;
	    name: string;
	    balance: number;
	    currency: string;
	
	    static createFrom(source: any = {}) {
	        return new PointsBalance(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.platform = source["platform"];
	        this.name = source["name"];
	        this.balance = source["balance"];
	        this.currency = source["currency"];
	    }
	}
	export class CashoutProgress {
	    minAmount: number;
	    minExclusive?: boolean;
	    currency: string;
	    percent: number;
	    eligible: boolean;
	    comparable: boolean;
	    method: string;
	    dashboardUrl: string;
	    notes: string;
	
	    static createFrom(source: any = {}) {
	        return new CashoutProgress(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.minAmount = source["minAmount"];
	        this.minExclusive = source["minExclusive"];
	        this.currency = source["currency"];
	        this.percent = source["percent"];
	        this.eligible = source["eligible"];
	        this.comparable = source["comparable"];
	        this.method = source["method"];
	        this.dashboardUrl = source["dashboardUrl"];
	        this.notes = source["notes"];
	    }
	}
	export class ServiceEarning {
	    platform: string;
	    name: string;
	    balance: number;
	    currency: string;
	    balanceDisplay: number;
	    convertible: boolean;
	    error: string;
	    cashout: CashoutProgress;
	
	    static createFrom(source: any = {}) {
	        return new ServiceEarning(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.platform = source["platform"];
	        this.name = source["name"];
	        this.balance = source["balance"];
	        this.currency = source["currency"];
	        this.balanceDisplay = source["balanceDisplay"];
	        this.convertible = source["convertible"];
	        this.error = source["error"];
	        this.cashout = this.convertValues(source["cashout"], CashoutProgress);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class AccountBalance {
	    platform: string;
	    accountId: string;
	    day: string;
	    balance: number;
	    currency: string;
	    pool: boolean;

	    static createFrom(source: any = {}) {
	        return new AccountBalance(source);
	    }

	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.platform = source["platform"];
	        this.accountId = source["accountId"];
	        this.day = source["day"];
	        this.balance = source["balance"];
	        this.currency = source["currency"];
	        this.pool = source["pool"];
	    }
	}
	export class EarningsSummary {
	    accounts?: AccountBalance[];
	    displayCurrency: string;
	    total: number;
	    totalKnown: boolean;
	    today: number;
	    month: number;
	    todayChange: number;
	    monthChange: number;
	    breakdown: ServiceEarning[];
	    points: PointsBalance[];
	    daily: DailyPoint[];
	    ratesStale: boolean;
	    ratesUpdated: string;
	    paidOut?: number;
	    earnedAllTime?: number;
	    unpricedPayouts: number;
	    fiatCurrencies?: string[];
	
	    static createFrom(source: any = {}) {
	        return new EarningsSummary(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.accounts = this.convertValues(source["accounts"], AccountBalance);
	        this.displayCurrency = source["displayCurrency"];
	        this.total = source["total"];
	        this.totalKnown = source["totalKnown"];
	        this.today = source["today"];
	        this.month = source["month"];
	        this.todayChange = source["todayChange"];
	        this.monthChange = source["monthChange"];
	        this.breakdown = this.convertValues(source["breakdown"], ServiceEarning);
	        this.points = this.convertValues(source["points"], PointsBalance);
	        this.daily = this.convertValues(source["daily"], DailyPoint);
	        this.ratesStale = source["ratesStale"];
	        this.ratesUpdated = source["ratesUpdated"];
	        this.paidOut = source["paidOut"];
	        this.earnedAllTime = source["earnedAllTime"];
	        this.unpricedPayouts = source["unpricedPayouts"];
	        this.fiatCurrencies = source["fiatCurrencies"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Notification {
	    level: string;
	    title: string;
	    message: string;
	    runtime?: boolean;
	    reminder?: obligations.Item;
	
	    static createFrom(source: any = {}) {
	        return new Notification(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.level = source["level"];
	        this.title = source["title"];
	        this.message = source["message"];
	        this.runtime = source["runtime"];
	        this.reminder = this.convertValues(source["reminder"], obligations.Item);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class AppState {
	    config: config.AppConfig;
	    runtime: runtime.Status;
	    services: catalog.Service[];
	    deployments: store.Deployment[];
	    outdatedServices: string[];
	    earnings: store.EarningsRecord[];
	    guides: runtime.InstallGuide[];
	    notifications: Notification[];
	    currencies: string[];
	    summary: EarningsSummary;
	    health: Record<string, store.HealthScore>;
	    producerStates: Record<string, health.Report>;
	    serviceDetails: Record<string, string>;
	    fleet?: FleetView;
	    pairing?: PairingStatus;
	    serverCommands?: ServerCommandsState;
	    hostname: string;
	    collectorFields: Record<string, Array<collectors.Field>>;
	    credentialChecks: string[];
	    scaling: Record<string, services.ScalingLimit>;
	    copies: Record<string, Array<runtime.ContainerInfo>>;
	    addedDevices: Record<string, string>;
	    retryingDevices: Record<string, string>;
	    stateBackups: statebackup.Row[];
	    drift: Record<string, Array<string>>;
	    isolation?: runtime.FenceStatus;
	    route: RouteState;
	    reminders: RemindersView;
	    stalls: StallAlert[];
	    stallsServer: string;
	    workerTargets: WorkerTarget[];
	    releaseNotice?: ReleaseNotice;
	
	    static createFrom(source: any = {}) {
	        return new AppState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.config = this.convertValues(source["config"], config.AppConfig);
	        this.runtime = this.convertValues(source["runtime"], runtime.Status);
	        this.services = this.convertValues(source["services"], catalog.Service);
	        this.deployments = this.convertValues(source["deployments"], store.Deployment);
	        this.outdatedServices = source["outdatedServices"];
	        this.earnings = this.convertValues(source["earnings"], store.EarningsRecord);
	        this.guides = this.convertValues(source["guides"], runtime.InstallGuide);
	        this.notifications = this.convertValues(source["notifications"], Notification);
	        this.currencies = source["currencies"];
	        this.summary = this.convertValues(source["summary"], EarningsSummary);
	        this.health = this.convertValues(source["health"], store.HealthScore, true);
	        this.producerStates = this.convertValues(source["producerStates"], health.Report, true);
	        this.serviceDetails = source["serviceDetails"];
	        this.fleet = this.convertValues(source["fleet"], FleetView);
	        this.pairing = this.convertValues(source["pairing"], PairingStatus);
	        this.serverCommands = this.convertValues(source["serverCommands"], ServerCommandsState);
	        this.hostname = source["hostname"];
	        this.collectorFields = this.convertValues(source["collectorFields"], Array<collectors.Field>, true);
	        this.credentialChecks = source["credentialChecks"];
	        this.scaling = this.convertValues(source["scaling"], services.ScalingLimit, true);
	        this.copies = this.convertValues(source["copies"], Array<runtime.ContainerInfo>, true);
	        this.addedDevices = source["addedDevices"];
	        this.retryingDevices = source["retryingDevices"];
	        this.stateBackups = this.convertValues(source["stateBackups"], statebackup.Row);
	        this.drift = source["drift"];
	        this.isolation = this.convertValues(source["isolation"], runtime.FenceStatus);
	        this.route = this.convertValues(source["route"], RouteState);
	        this.reminders = this.convertValues(source["reminders"], RemindersView);
	        this.stalls = this.convertValues(source["stalls"], StallAlert);
	        this.stallsServer = source["stallsServer"];
	        this.workerTargets = this.convertValues(source["workerTargets"], WorkerTarget);
	        this.releaseNotice = this.convertValues(source["releaseNotice"], ReleaseNotice);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class CollectorSetting {
	    slug: string;
	    name: string;
	    configured: boolean;
	    collector: string;
	
	    static createFrom(source: any = {}) {
	        return new CollectorSetting(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.name = source["name"];
	        this.configured = source["configured"];
	        this.collector = source["collector"];
	    }
	}
	export class CredentialView {
	    values: Record<string, string>;
	    savedSecrets: Record<string, boolean>;
	
	    static createFrom(source: any = {}) {
	        return new CredentialView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.values = source["values"];
	        this.savedSecrets = source["savedSecrets"];
	    }
	}
	
	
	export class EnvSetting {
	    key: string;
	    label: string;
	    value: string;
	    source: string;
	    secret: boolean;
	    readOnly: boolean;
	    help: string;
	
	    static createFrom(source: any = {}) {
	        return new EnvSetting(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.label = source["label"];
	        this.value = source["value"];
	        this.source = source["source"];
	        this.secret = source["secret"];
	        this.readOnly = source["readOnly"];
	        this.help = source["help"];
	    }
	}
	export class FirmwareRestart {
	    started: boolean;
	    reopens: boolean;
	
	    static createFrom(source: any = {}) {
	        return new FirmwareRestart(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.started = source["started"];
	        this.reopens = source["reopens"];
	    }
	}
	export class FleetReach {
	    open: boolean;
	    hubOff: boolean;
	    thisPcOnly: boolean;
	    notListening: boolean;
	    listen: string;
	    restartPending: boolean;
	
	    static createFrom(source: any = {}) {
	        return new FleetReach(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.open = source["open"];
	        this.hubOff = source["hubOff"];
	        this.thisPcOnly = source["thisPcOnly"];
	        this.notListening = source["notListening"];
	        this.listen = source["listen"];
	        this.restartPending = source["restartPending"];
	    }
	}
	export class WorkerCommandsView {
	    reason: string;
	    copies: store.FleetContainer[];
	
	    static createFrom(source: any = {}) {
	        return new WorkerCommandsView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.reason = source["reason"];
	        this.copies = this.convertValues(source["copies"], store.FleetContainer);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class FleetState {
	    workers: number;
	    mobiles: number;
	    online: number;
	    services: number;
	    devices: store.FleetDevice[];
	    uiUrl: string;
	    localApiUrl: string;
	    reach: FleetReach;
	    apiKey: string;
	    apiListening: boolean;
	    workerSnippet: string;
	    mobileSnippet: string;
	    workerCommands: Record<string, WorkerCommandsView>;
	    miners: Record<string, miners.Snapshot>;
	
	    static createFrom(source: any = {}) {
	        return new FleetState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.workers = source["workers"];
	        this.mobiles = source["mobiles"];
	        this.online = source["online"];
	        this.services = source["services"];
	        this.devices = this.convertValues(source["devices"], store.FleetDevice);
	        this.uiUrl = source["uiUrl"];
	        this.localApiUrl = source["localApiUrl"];
	        this.reach = this.convertValues(source["reach"], FleetReach);
	        this.apiKey = source["apiKey"];
	        this.apiListening = source["apiListening"];
	        this.workerSnippet = source["workerSnippet"];
	        this.mobileSnippet = source["mobileSnippet"];
	        this.workerCommands = this.convertValues(source["workerCommands"], WorkerCommandsView, true);
	        this.miners = this.convertValues(source["miners"], miners.Snapshot, true);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	export class HostCheckResult {
	    facts: winvm.HostFacts;
	    runtime: runtime.Status;
	    steps: winvm.Step[];
	    runtimeNotice?: Notification;
	    setupFinished: boolean;
	
	    static createFrom(source: any = {}) {
	        return new HostCheckResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.facts = this.convertValues(source["facts"], winvm.HostFacts);
	        this.runtime = this.convertValues(source["runtime"], runtime.Status);
	        this.steps = this.convertValues(source["steps"], winvm.Step);
	        this.runtimeNotice = this.convertValues(source["runtimeNotice"], Notification);
	        this.setupFinished = source["setupFinished"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ImageUpdateApp {
	    slug: string;
	    name: string;
	
	    static createFrom(source: any = {}) {
	        return new ImageUpdateApp(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.name = source["name"];
	    }
	}
	export class ImageUpdateRow {
	    id: number;
	    // Go type: time
	    at: any;
	    slug: string;
	    result: string;
	    oldImage: string;
	    newImage: string;
	    oldDigest: string;
	    newDigest: string;
	    detail: string;
	    cleared: boolean;
	    name: string;
	
	    static createFrom(source: any = {}) {
	        return new ImageUpdateRow(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.at = this.convertValues(source["at"], null);
	        this.slug = source["slug"];
	        this.result = source["result"];
	        this.oldImage = source["oldImage"];
	        this.newImage = source["newImage"];
	        this.oldDigest = source["oldDigest"];
	        this.newDigest = source["newDigest"];
	        this.detail = source["detail"];
	        this.cleared = source["cleared"];
	        this.name = source["name"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ImageUpdatesView {
	    settings: config.ImageUpdates;
	    settleSeconds: number;
	    apps: ImageUpdateApp[];
	    history: ImageUpdateRow[];
	    running: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ImageUpdatesView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.settings = this.convertValues(source["settings"], config.ImageUpdates);
	        this.settleSeconds = source["settleSeconds"];
	        this.apps = this.convertValues(source["apps"], ImageUpdateApp);
	        this.history = this.convertValues(source["history"], ImageUpdateRow);
	        this.running = source["running"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ImportApplyRequest {
	    source: string;
	    files: importers.File[];
	    slugs: string[];
	    extra: Record<string, any>;
	
	    static createFrom(source: any = {}) {
	        return new ImportApplyRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.source = source["source"];
	        this.files = this.convertValues(source["files"], importers.File);
	        this.slugs = source["slugs"];
	        this.extra = source["extra"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ImportRequest {
	    source: string;
	    files: importers.File[];
	
	    static createFrom(source: any = {}) {
	        return new ImportRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.source = source["source"];
	        this.files = this.convertValues(source["files"], importers.File);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ImportResult {
	    saved: string[];
	    kept: Record<string, Array<string>>;
	
	    static createFrom(source: any = {}) {
	        return new ImportResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.saved = source["saved"];
	        this.kept = source["kept"];
	    }
	}
	export class IsolationResult {
	    status: runtime.FenceStatus;
	    moved: string[];
	    failed: Record<string, string>;
	
	    static createFrom(source: any = {}) {
	        return new IsolationResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.status = this.convertValues(source["status"], runtime.FenceStatus);
	        this.moved = source["moved"];
	        this.failed = source["failed"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class JoinRequest {
	    block: string;
	    url: string;
	    key: string;
	
	    static createFrom(source: any = {}) {
	        return new JoinRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.block = source["block"];
	        this.url = source["url"];
	        this.key = source["key"];
	    }
	}
	export class JoinResult {
	    ok: boolean;
	    code: string;
	    message: string;
	    serverUrl: string;
	    serverHost: string;
	    name: string;
	    workerId: number;
	    hubWasOn: boolean;
	    hubDevices: string[];
	    serverCommandsOn: boolean;
	
	    static createFrom(source: any = {}) {
	        return new JoinResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.ok = source["ok"];
	        this.code = source["code"];
	        this.message = source["message"];
	        this.serverUrl = source["serverUrl"];
	        this.serverHost = source["serverHost"];
	        this.name = source["name"];
	        this.workerId = source["workerId"];
	        this.hubWasOn = source["hubWasOn"];
	        this.hubDevices = source["hubDevices"];
	        this.serverCommandsOn = source["serverCommandsOn"];
	    }
	}
	export class LanguageState {
	    preference: string;
	    active: string;
	    system: string;
	    languages: i18n.Language[];
	    messages: Record<string, string>;
	
	    static createFrom(source: any = {}) {
	        return new LanguageState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.preference = source["preference"];
	        this.active = source["active"];
	        this.system = source["system"];
	        this.languages = this.convertValues(source["languages"], i18n.Language);
	        this.messages = source["messages"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class LeaveResult {
	    serverUrl: string;
	    name: string;
	    firewallError: string;
	
	    static createFrom(source: any = {}) {
	        return new LeaveResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.serverUrl = source["serverUrl"];
	        this.name = source["name"];
	        this.firewallError = source["firewallError"];
	    }
	}
	export class ModeState {
	    mode: string;
	    name: string;
	    pairing?: PairingStatus;
	    hubOn: boolean;
	    hubDevices: string[];
	    firewallCleanup: string;
	
	    static createFrom(source: any = {}) {
	        return new ModeState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.mode = source["mode"];
	        this.name = source["name"];
	        this.pairing = this.convertValues(source["pairing"], PairingStatus);
	        this.hubOn = source["hubOn"];
	        this.hubDevices = source["hubDevices"];
	        this.firewallCleanup = source["firewallCleanup"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	
	export class ProxyCandidate {
	    slug: string;
	    name: string;
	    refusal: string;
	    needs: string[];
	    udp: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ProxyCandidate(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.name = source["name"];
	        this.refusal = source["refusal"];
	        this.needs = source["needs"];
	        this.udp = source["udp"];
	    }
	}
	export class ProxiesState {
	    proxies: proxies.View[];
	    candidates: ProxyCandidate[];
	    tunnelImage: string;
	    tunnelImageError: string;
	
	    static createFrom(source: any = {}) {
	        return new ProxiesState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.proxies = this.convertValues(source["proxies"], proxies.View);
	        this.candidates = this.convertValues(source["candidates"], ProxyCandidate);
	        this.tunnelImage = source["tunnelImage"];
	        this.tunnelImageError = source["tunnelImageError"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	
	export class RestoreVolume {
	    target: string;
	    volume: string;
	
	    static createFrom(source: any = {}) {
	        return new RestoreVolume(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.target = source["target"];
	        this.volume = source["volume"];
	    }
	}
	export class RestorePreview {
	    token: string;
	    file: string;
	    slug: string;
	    service: string;
	    bytes: number;
	    sha256: string;
	    known: boolean;
	    madeOn: string;
	    container: string;
	    creates: RestoreVolume[];
	    ok: boolean;
	    why: string;
	    runsOn: string[];
	    needsName: boolean;
	
	    static createFrom(source: any = {}) {
	        return new RestorePreview(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.token = source["token"];
	        this.file = source["file"];
	        this.slug = source["slug"];
	        this.service = source["service"];
	        this.bytes = source["bytes"];
	        this.sha256 = source["sha256"];
	        this.known = source["known"];
	        this.madeOn = source["madeOn"];
	        this.container = source["container"];
	        this.creates = this.convertValues(source["creates"], RestoreVolume);
	        this.ok = source["ok"];
	        this.why = source["why"];
	        this.runsOn = source["runsOn"];
	        this.needsName = source["needsName"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	
	
	
	
	export class SettingsState {
	    environment: EnvSetting[];
	    collectors: CollectorSetting[];
	    config: config.AppConfig;
	
	    static createFrom(source: any = {}) {
	        return new SettingsState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.environment = this.convertValues(source["environment"], EnvSetting);
	        this.collectors = this.convertValues(source["collectors"], CollectorSetting);
	        this.config = this.convertValues(source["config"], config.AppConfig);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SetupStepResult {
	    step: string;
	    op: string;
	    state: string;
	    text: string;
	    code?: string;
	    retry?: string;
	    url?: string;
	    reopens: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SetupStepResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.step = source["step"];
	        this.op = source["op"];
	        this.state = source["state"];
	        this.text = source["text"];
	        this.code = source["code"];
	        this.retry = source["retry"];
	        this.url = source["url"];
	        this.reopens = source["reopens"];
	    }
	}
	
	export class UnfinishedRestore {
	    slug: string;
	    service: string;
	    volumes: string[];
	    startedAt: string;
	
	    static createFrom(source: any = {}) {
	        return new UnfinishedRestore(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.service = source["service"];
	        this.volumes = source["volumes"];
	        this.startedAt = source["startedAt"];
	    }
	}
	export class WalletChoice {
	    mode: string;
	    phrase: string;
	
	    static createFrom(source: any = {}) {
	        return new WalletChoice(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.mode = source["mode"];
	        this.phrase = source["phrase"];
	    }
	}
	export class WalletOutcome {
	    created: boolean;
	    migrated: boolean;
	    address: string;
	    phrase?: string;
	
	    static createFrom(source: any = {}) {
	        return new WalletOutcome(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.created = source["created"];
	        this.migrated = source["migrated"];
	        this.address = source["address"];
	        this.phrase = source["phrase"];
	    }
	}
	export class WalletDeployResult {
	    deployment: store.Deployment;
	    wallet?: WalletOutcome;
	
	    static createFrom(source: any = {}) {
	        return new WalletDeployResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.deployment = this.convertValues(source["deployment"], store.Deployment);
	        this.wallet = this.convertValues(source["wallet"], WalletOutcome);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	export class WorkerDeployRequest {
	    workerId: number;
	    values: Record<string, string>;
	    image: string;
	    confirmed: boolean;
	    allowSharedIdentity: boolean;
	    replaceExisting: boolean;
	    expectedContainer: string;
	    workerIdentity: string;
	
	    static createFrom(source: any = {}) {
	        return new WorkerDeployRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.workerId = source["workerId"];
	        this.values = source["values"];
	        this.image = source["image"];
	        this.confirmed = source["confirmed"];
	        this.allowSharedIdentity = source["allowSharedIdentity"];
	        this.replaceExisting = source["replaceExisting"];
	        this.expectedContainer = source["expectedContainer"];
	        this.workerIdentity = source["workerIdentity"];
	    }
	}
	export class WorkerDeployResult {
	    ask: string;
	    message: string;
	    worker: string;
	    containerId: string;
	    notes: string[];
	    credentialWarning?: string;
	    expectedContainer?: string;
	    workerIdentity?: string;
	
	    static createFrom(source: any = {}) {
	        return new WorkerDeployResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.ask = source["ask"];
	        this.message = source["message"];
	        this.worker = source["worker"];
	        this.containerId = source["containerId"];
	        this.notes = source["notes"];
	        this.credentialWarning = source["credentialWarning"];
	        this.expectedContainer = source["expectedContainer"];
	        this.workerIdentity = source["workerIdentity"];
	    }
	}
	

}

export namespace miners {
	
	export class Device {
	    target: string;
	    protocol: string;
	    ok: boolean;
	    error?: string;
	    read_at: string;
	    hashrate_ghs?: number;
	    hashrate_avg_ghs?: number;
	    watts?: number;
	    temp_c?: number;
	    vr_temp_c?: number;
	    best_diff?: number;
	    best_session_diff?: number;
	    uptime_s?: number;
	    model?: string;
	    firmware?: string;
	    pool_url?: string;
	    pool_user?: string;
	
	    static createFrom(source: any = {}) {
	        return new Device(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.target = source["target"];
	        this.protocol = source["protocol"];
	        this.ok = source["ok"];
	        this.error = source["error"];
	        this.read_at = source["read_at"];
	        this.hashrate_ghs = source["hashrate_ghs"];
	        this.hashrate_avg_ghs = source["hashrate_avg_ghs"];
	        this.watts = source["watts"];
	        this.temp_c = source["temp_c"];
	        this.vr_temp_c = source["vr_temp_c"];
	        this.best_diff = source["best_diff"];
	        this.best_session_diff = source["best_session_diff"];
	        this.uptime_s = source["uptime_s"];
	        this.model = source["model"];
	        this.firmware = source["firmware"];
	        this.pool_url = source["pool_url"];
	        this.pool_user = source["pool_user"];
	    }
	}
	export class Snapshot {
	    read_at?: string;
	    errors: string[];
	    devices: Device[];
	
	    static createFrom(source: any = {}) {
	        return new Snapshot(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.read_at = source["read_at"];
	        this.errors = source["errors"];
	        this.devices = this.convertValues(source["devices"], Device);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace obligations {
	
	export class Item {
	    slug: string;
	    name: string;
	    rule: string;
	    kind: string;
	    action: string;
	    title: string;
	    loss: string;
	    occurrence: string;
	    stage: string;
	    due: string;
	    daysLeft?: number;
	    censored: boolean;
	    closes: string;
	    how: string;
	    url: string;
	    source: string;
	    checked: string;
	    canDone: boolean;
	    canSnooze: boolean;
	    balance?: number;
	    currency?: string;
	    balanceUsd?: number;
	
	    static createFrom(source: any = {}) {
	        return new Item(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.name = source["name"];
	        this.rule = source["rule"];
	        this.kind = source["kind"];
	        this.action = source["action"];
	        this.title = source["title"];
	        this.loss = source["loss"];
	        this.occurrence = source["occurrence"];
	        this.stage = source["stage"];
	        this.due = source["due"];
	        this.daysLeft = source["daysLeft"];
	        this.censored = source["censored"];
	        this.closes = source["closes"];
	        this.how = source["how"];
	        this.url = source["url"];
	        this.source = source["source"];
	        this.checked = source["checked"];
	        this.canDone = source["canDone"];
	        this.canSnooze = source["canSnooze"];
	        this.balance = source["balance"];
	        this.currency = source["currency"];
	        this.balanceUsd = source["balanceUsd"];
	    }
	}
	export class Muted {
	    slug: string;
	    rule: string;
	    name: string;
	    title: string;
	
	    static createFrom(source: any = {}) {
	        return new Muted(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.rule = source["rule"];
	        this.name = source["name"];
	        this.title = source["title"];
	    }
	}

}

export namespace preflight {
	
	export class Finding {
	    verdict: string;
	    message: string;
	
	    static createFrom(source: any = {}) {
	        return new Finding(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.verdict = source["verdict"];
	        this.message = source["message"];
	    }
	}
	export class Report {
	    slug: string;
	    name: string;
	    verdict: string;
	    summary: string;
	    findings: Finding[];
	    notChecked: string[];
	    machineArch: string;
	    blocking: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Report(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.name = source["name"];
	        this.verdict = source["verdict"];
	        this.summary = source["summary"];
	        this.findings = this.convertValues(source["findings"], Finding);
	        this.notChecked = source["notChecked"];
	        this.machineArch = source["machineArch"];
	        this.blocking = source["blocking"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace proxies {
	
	export class CapView {
	    enabled: boolean;
	    capBytes: number;
	    thresholdPct: number;
	    resetDay: number;
	    usedBytes: number;
	    periodStart: string;
	    cappedAt: string;
	    capReason: string;
	
	    static createFrom(source: any = {}) {
	        return new CapView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.capBytes = source["capBytes"];
	        this.thresholdPct = source["thresholdPct"];
	        this.resetDay = source["resetDay"];
	        this.usedBytes = source["usedBytes"];
	        this.periodStart = source["periodStart"];
	        this.cappedAt = source["cappedAt"];
	        this.capReason = source["capReason"];
	    }
	}
	export class CopyView {
	    slug: string;
	    name: string;
	    status: string;
	    tunnelStatus: string;
	    exitIp: string;
	    exitCountry: string;
	    stoppedByCap: boolean;
	    tripped: boolean;
	    reduced: string[];
	
	    static createFrom(source: any = {}) {
	        return new CopyView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.name = source["name"];
	        this.status = source["status"];
	        this.tunnelStatus = source["tunnelStatus"];
	        this.exitIp = source["exitIp"];
	        this.exitCountry = source["exitCountry"];
	        this.stoppedByCap = source["stoppedByCap"];
	        this.tripped = source["tripped"];
	        this.reduced = source["reduced"];
	    }
	}
	export class ImportView {
	    line: number;
	    ok: boolean;
	    kind: string;
	    host: string;
	    port: number;
	    hasUser: boolean;
	    hasPassword: boolean;
	    error: string;
	    duplicateOfLine: number;
	    duplicateOfProxy: number;
	
	    static createFrom(source: any = {}) {
	        return new ImportView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.line = source["line"];
	        this.ok = source["ok"];
	        this.kind = source["kind"];
	        this.host = source["host"];
	        this.port = source["port"];
	        this.hasUser = source["hasUser"];
	        this.hasPassword = source["hasPassword"];
	        this.error = source["error"];
	        this.duplicateOfLine = source["duplicateOfLine"];
	        this.duplicateOfProxy = source["duplicateOfProxy"];
	    }
	}
	export class TestResult {
	    ok: boolean;
	    at: string;
	    error: string;
	
	    static createFrom(source: any = {}) {
	        return new TestResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.ok = source["ok"];
	        this.at = source["at"];
	        this.error = source["error"];
	    }
	}
	export class View {
	    id: number;
	    name: string;
	    kind: string;
	    host: string;
	    port: number;
	    exitNode: string;
	    loginServer: string;
	    rotating: boolean;
	    secrets: Record<string, boolean>;
	    cap: CapView;
	    lastExitIp: string;
	    lastCountry: string;
	    lastCheckedAt: string;
	    lastTest?: TestResult;
	    copies: CopyView[];
	
	    static createFrom(source: any = {}) {
	        return new View(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.kind = source["kind"];
	        this.host = source["host"];
	        this.port = source["port"];
	        this.exitNode = source["exitNode"];
	        this.loginServer = source["loginServer"];
	        this.rotating = source["rotating"];
	        this.secrets = source["secrets"];
	        this.cap = this.convertValues(source["cap"], CapView);
	        this.lastExitIp = source["lastExitIp"];
	        this.lastCountry = source["lastCountry"];
	        this.lastCheckedAt = source["lastCheckedAt"];
	        this.lastTest = this.convertValues(source["lastTest"], TestResult);
	        this.copies = this.convertValues(source["copies"], CopyView);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace runtime {
	
	export class AdminStep {
	    needed: boolean;
	    kind?: string;
	    ruleName?: string;
	    replaceRule?: boolean;
	    program?: string;
	    networks?: string[];
	    removeRuleName?: string;
	
	    static createFrom(source: any = {}) {
	        return new AdminStep(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.needed = source["needed"];
	        this.kind = source["kind"];
	        this.ruleName = source["ruleName"];
	        this.replaceRule = source["replaceRule"];
	        this.program = source["program"];
	        this.networks = source["networks"];
	        this.removeRuleName = source["removeRuleName"];
	    }
	}
	export class ContainerInfo {
	    slug: string;
	    containerId: string;
	    name: string;
	    image: string;
	    status: string;
	    cpuPercent: number;
	    memoryMb: number;
	    instance: number;
	
	    static createFrom(source: any = {}) {
	        return new ContainerInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.containerId = source["containerId"];
	        this.name = source["name"];
	        this.image = source["image"];
	        this.status = source["status"];
	        this.cpuPercent = source["cpuPercent"];
	        this.memoryMb = source["memoryMb"];
	        this.instance = source["instance"];
	    }
	}
	export class DataMount {
	    target: string;
	    source: string;
	    volume: boolean;
	    critical: boolean;
	    holds: string;
	
	    static createFrom(source: any = {}) {
	        return new DataMount(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.target = source["target"];
	        this.source = source["source"];
	        this.volume = source["volume"];
	        this.critical = source["critical"];
	        this.holds = source["holds"];
	    }
	}
	export class FenceStatus {
	    mode: string;
	    setting: string;
	    state: string;
	    backend: string;
	    error: string;
	    outside: string[];
	    inside: string[];
	    outsideStopped: string[];
	    waiting: string[];
	
	    static createFrom(source: any = {}) {
	        return new FenceStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.mode = source["mode"];
	        this.setting = source["setting"];
	        this.state = source["state"];
	        this.backend = source["backend"];
	        this.error = source["error"];
	        this.outside = source["outside"];
	        this.inside = source["inside"];
	        this.outsideStopped = source["outsideStopped"];
	        this.waiting = source["waiting"];
	    }
	}
	export class ImageUpdateResult {
	    OldImage: string;
	    NewImage: string;
	    OldKept: string;
	
	    static createFrom(source: any = {}) {
	        return new ImageUpdateResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.OldImage = source["OldImage"];
	        this.NewImage = source["NewImage"];
	        this.OldKept = source["OldKept"];
	    }
	}
	export class InstallGuide {
	    id: string;
	    name: string;
	    description: string;
	    platforms: string[];
	    url: string;
	    commands: string[];
	    notes: string[];
	
	    static createFrom(source: any = {}) {
	        return new InstallGuide(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.description = source["description"];
	        this.platforms = source["platforms"];
	        this.url = source["url"];
	        this.commands = source["commands"];
	        this.notes = source["notes"];
	    }
	}
	export class ManagedRuntimePlan {
	    summary: string;
	    phases: string[];
	    risks: string[];
	    providers: string[];
	
	    static createFrom(source: any = {}) {
	        return new ManagedRuntimePlan(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.summary = source["summary"];
	        this.phases = source["phases"];
	        this.risks = source["risks"];
	        this.providers = source["providers"];
	    }
	}
	export class RemovalPlan {
	    slug: string;
	    name: string;
	    volumes: DataMount[];
	    binds: DataMount[];
	    catalogKnown: boolean;
	
	    static createFrom(source: any = {}) {
	        return new RemovalPlan(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.name = source["name"];
	        this.volumes = this.convertValues(source["volumes"], DataMount);
	        this.binds = this.convertValues(source["binds"], DataMount);
	        this.catalogKnown = source["catalogKnown"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class RestoreResult {
	    containerId: string;
	    name: string;
	    image: string;
	    targets: string[];
	    files: number;
	    started: boolean;
	    waiting?: string;
	    left?: string[];
	
	    static createFrom(source: any = {}) {
	        return new RestoreResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.containerId = source["containerId"];
	        this.name = source["name"];
	        this.image = source["image"];
	        this.targets = source["targets"];
	        this.files = source["files"];
	        this.started = source["started"];
	        this.waiting = source["waiting"];
	        this.left = source["left"];
	    }
	}
	export class Status {
	    available: boolean;
	    nativeAvailable: boolean;
	    nativeServices: string[];
	    setupTask?: string;
	    kind: string;
	    reason: string;
	    message: string;
	    version: string;
	    context: string;
	    tools: Record<string, string>;
	
	    static createFrom(source: any = {}) {
	        return new Status(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.available = source["available"];
	        this.nativeAvailable = source["nativeAvailable"];
	        this.nativeServices = source["nativeServices"];
	        this.setupTask = source["setupTask"];
	        this.kind = source["kind"];
	        this.reason = source["reason"];
	        this.message = source["message"];
	        this.version = source["version"];
	        this.context = source["context"];
	        this.tools = source["tools"];
	    }
	}
	export class WalletResult {
	    Created: boolean;
	    Migrated: boolean;
	    Address: string;
	    Phrase: string;
	
	    static createFrom(source: any = {}) {
	        return new WalletResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.Created = source["Created"];
	        this.Migrated = source["Migrated"];
	        this.Address = source["Address"];
	        this.Phrase = source["Phrase"];
	    }
	}

}

export namespace securevm {
	
	export class App {
	    slug: string;
	    name: string;
	    placement: string;
	    canVm: boolean;
	    locked: string;
	    installed: string;
	    running: string;
	    signedIn: string;
	    detail: string;
	    note: string;
	    layers: string[];
	    record: string;
	
	    static createFrom(source: any = {}) {
	        return new App(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.name = source["name"];
	        this.placement = source["placement"];
	        this.canVm = source["canVm"];
	        this.locked = source["locked"];
	        this.installed = source["installed"];
	        this.running = source["running"];
	        this.signedIn = source["signedIn"];
	        this.detail = source["detail"];
	        this.note = source["note"];
	        this.layers = source["layers"];
	        this.record = source["record"];
	    }
	}
	export class Cost {
	    memoryGb: number;
	    cores: number;
	    diskGb: number;
	    downloadGb: number;
	
	    static createFrom(source: any = {}) {
	        return new Cost(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.memoryGb = source["memoryGb"];
	        this.cores = source["cores"];
	        this.diskGb = source["diskGb"];
	        this.downloadGb = source["downloadGb"];
	    }
	}
	export class Cut {
	    // Go type: time
	    at: any;
	    reason: string;
	
	    static createFrom(source: any = {}) {
	        return new Cut(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.at = this.convertValues(source["at"], null);
	        this.reason = source["reason"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class NetCheck {
	    id: string;
	    state: string;
	    detail: string;
	
	    static createFrom(source: any = {}) {
	        return new NetCheck(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.state = source["state"];
	        this.detail = source["detail"];
	    }
	}
	export class ProofStep {
	    id: string;
	    kind: string;
	    outcome: string;
	    detail: string;
	
	    static createFrom(source: any = {}) {
	        return new ProofStep(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.kind = source["kind"];
	        this.outcome = source["outcome"];
	        this.detail = source["detail"];
	    }
	}
	export class Proof {
	    // Go type: time
	    at: any;
	    green: boolean;
	    steps: ProofStep[];
	    why: string;
	
	    static createFrom(source: any = {}) {
	        return new Proof(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.at = this.convertValues(source["at"], null);
	        this.green = source["green"];
	        this.steps = this.convertValues(source["steps"], ProofStep);
	        this.why = source["why"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class RemoveResult {
	    removed: string[];
	    kept: string[];
	    left: string[];
	
	    static createFrom(source: any = {}) {
	        return new RemoveResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.removed = source["removed"];
	        this.kept = source["kept"];
	        this.left = source["left"];
	    }
	}
	export class Status {
	    platform: string;
	    noScreen: boolean;
	    adminCommand: string;
	    removeHostCopies: boolean;
	    available: boolean;
	    unavailable: string;
	    installed: boolean;
	    updateNeeded: boolean;
	    unfinished: boolean;
	    leftovers: boolean;
	    mediaEditable: boolean;
	    needsMedia: boolean;
	    network: string;
	    fence: string;
	    reason: string;
	    hint: string;
	    guardWords: string;
	    checked: string;
	    cuts: Cut[];
	    netChecks: NetCheck[];
	    changes: string[];
	    // Go type: time
	    provedAt: any;
	    proving: boolean;
	    blocked?: number;
	    // Go type: time
	    blockedSince: any;
	    busy: string;
	    step: string;
	    fraction: number;
	    lastError: string;
	    startError: string;
	    guestLimit: boolean;
	    freeDisk: number;
	    lowDisk: boolean;
	    cost: Cost;
	    proof?: Proof;
	    apps: App[];
	    removal?: RemoveResult;
	
	    static createFrom(source: any = {}) {
	        return new Status(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.platform = source["platform"];
	        this.noScreen = source["noScreen"];
	        this.adminCommand = source["adminCommand"];
	        this.removeHostCopies = source["removeHostCopies"];
	        this.available = source["available"];
	        this.unavailable = source["unavailable"];
	        this.installed = source["installed"];
	        this.updateNeeded = source["updateNeeded"];
	        this.unfinished = source["unfinished"];
	        this.leftovers = source["leftovers"];
	        this.mediaEditable = source["mediaEditable"];
	        this.needsMedia = source["needsMedia"];
	        this.network = source["network"];
	        this.fence = source["fence"];
	        this.reason = source["reason"];
	        this.hint = source["hint"];
	        this.guardWords = source["guardWords"];
	        this.checked = source["checked"];
	        this.cuts = this.convertValues(source["cuts"], Cut);
	        this.netChecks = this.convertValues(source["netChecks"], NetCheck);
	        this.changes = source["changes"];
	        this.provedAt = this.convertValues(source["provedAt"], null);
	        this.proving = source["proving"];
	        this.blocked = source["blocked"];
	        this.blockedSince = this.convertValues(source["blockedSince"], null);
	        this.busy = source["busy"];
	        this.step = source["step"];
	        this.fraction = source["fraction"];
	        this.lastError = source["lastError"];
	        this.startError = source["startError"];
	        this.guestLimit = source["guestLimit"];
	        this.freeDisk = source["freeDisk"];
	        this.lowDisk = source["lowDisk"];
	        this.cost = this.convertValues(source["cost"], Cost);
	        this.proof = this.convertValues(source["proof"], Proof);
	        this.apps = this.convertValues(source["apps"], App);
	        this.removal = this.convertValues(source["removal"], RemoveResult);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class UndoPlan {
	    earners: string[];
	    kept: string[];
	
	    static createFrom(source: any = {}) {
	        return new UndoPlan(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.earners = source["earners"];
	        this.kept = source["kept"];
	    }
	}

}

export namespace services {
	
	export class RemovalResult {
	    volumesPresent: string[];
	    checked: boolean;
	    cli: string;
	    engine: string;
	
	    static createFrom(source: any = {}) {
	        return new RemovalResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.volumesPresent = source["volumesPresent"];
	        this.checked = source["checked"];
	        this.cli = source["cli"];
	        this.engine = source["engine"];
	    }
	}

	export class CustomEnv {
	    key: string;
	    value: string;
	    secret: boolean;
	
	    static createFrom(source: any = {}) {
	        return new CustomEnv(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.value = source["value"];
	        this.secret = source["secret"];
	    }
	}
	export class CustomDefinition {
	    name: string;
	    image: string;
	    env: CustomEnv[];
	    command: string;
	    dataPath: string;
	    memLimit: string;
	
	    static createFrom(source: any = {}) {
	        return new CustomDefinition(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.image = source["image"];
	        this.env = this.convertValues(source["env"], CustomEnv);
	        this.command = source["command"];
	        this.dataPath = source["dataPath"];
	        this.memLimit = source["memLimit"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class CustomEnvView {
	    key: string;
	    value: string;
	    secret: boolean;
	    isSet: boolean;
	
	    static createFrom(source: any = {}) {
	        return new CustomEnvView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.value = source["value"];
	        this.secret = source["secret"];
	        this.isSet = source["isSet"];
	    }
	}
	export class CustomServiceView {
	    slug: string;
	    name: string;
	    image: string;
	    env: CustomEnvView[];
	    command: string;
	    dataPath: string;
	    memLimit: string;
	    volume: string;
	    warnings: string[];
	
	    static createFrom(source: any = {}) {
	        return new CustomServiceView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.name = source["name"];
	        this.image = source["image"];
	        this.env = this.convertValues(source["env"], CustomEnvView);
	        this.command = source["command"];
	        this.dataPath = source["dataPath"];
	        this.memLimit = source["memLimit"];
	        this.volume = source["volume"];
	        this.warnings = source["warnings"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ProxiedResult {
	    exitIp: string;
	    country: string;
	    warning: string;
	
	    static createFrom(source: any = {}) {
	        return new ProxiedResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.exitIp = source["exitIp"];
	        this.country = source["country"];
	        this.warning = source["warning"];
	    }
	}
	export class ProxyImportAdded {
	    line: number;
	    id: number;
	
	    static createFrom(source: any = {}) {
	        return new ProxyImportAdded(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.line = source["line"];
	        this.id = source["id"];
	    }
	}
	export class ProxyImportCounts {
	    ok: number;
	    duplicate: number;
	    error: number;
	    added: number;
	
	    static createFrom(source: any = {}) {
	        return new ProxyImportCounts(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.ok = source["ok"];
	        this.duplicate = source["duplicate"];
	        this.error = source["error"];
	        this.added = source["added"];
	    }
	}
	export class ProxyImportResult {
	    lines: proxies.ImportView[];
	    added: ProxyImportAdded[];
	    counts: ProxyImportCounts;
	
	    static createFrom(source: any = {}) {
	        return new ProxyImportResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.lines = this.convertValues(source["lines"], proxies.ImportView);
	        this.added = this.convertValues(source["added"], ProxyImportAdded);
	        this.counts = this.convertValues(source["counts"], ProxyImportCounts);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ProxyTestResult {
	    exitIp: string;
	    country: string;
	    ms: number;
	
	    static createFrom(source: any = {}) {
	        return new ProxyTestResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.exitIp = source["exitIp"];
	        this.country = source["country"];
	        this.ms = source["ms"];
	    }
	}
	export class ScalingLimit {
	    max: number;
	    reason: string;
	
	    static createFrom(source: any = {}) {
	        return new ScalingLimit(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.max = source["max"];
	        this.reason = source["reason"];
	    }
	}

}

export namespace setupresume {
	
	export class View {
	    active: boolean;
	    flow: string;
	    step: string;
	    restarted: string;
	    exeMoved: boolean;
	    attempts: number;
	    fromRunOnce: boolean;
	    finish: string;
	    signedIn: boolean;
	
	    static createFrom(source: any = {}) {
	        return new View(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.active = source["active"];
	        this.flow = source["flow"];
	        this.step = source["step"];
	        this.restarted = source["restarted"];
	        this.exeMoved = source["exeMoved"];
	        this.attempts = source["attempts"];
	        this.fromRunOnce = source["fromRunOnce"];
	        this.finish = source["finish"];
	        this.signedIn = source["signedIn"];
	    }
	}

}

export namespace statebackup {
	
	export class Volume {
	    target: string;
	    holds: string;
	
	    static createFrom(source: any = {}) {
	        return new Volume(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.target = source["target"];
	        this.holds = source["holds"];
	    }
	}
	export class Row {
	    slug: string;
	    name: string;
	    volumes: Volume[];
	    state: string;
	    confirmedAt: string;
	    method: string;
	    tracksChanges: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Row(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.name = source["name"];
	        this.volumes = this.convertValues(source["volumes"], Volume);
	        this.state = source["state"];
	        this.confirmedAt = source["confirmedAt"];
	        this.method = source["method"];
	        this.tracksChanges = source["tracksChanges"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace store {
	
	export class ActivityAlert {
	    kind: string;
	    subject: string;
	    message: string;
	    createdAt: number;
	
	    static createFrom(source: any = {}) {
	        return new ActivityAlert(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.subject = source["subject"];
	        this.message = source["message"];
	        this.createdAt = source["createdAt"];
	    }
	}
	export class ActivityPoint {
	    t: number;
	    opens?: number;
	    attemptFails?: number;
	    estMax?: number;
	
	    static createFrom(source: any = {}) {
	        return new ActivityPoint(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.t = source["t"];
	        this.opens = source["opens"];
	        this.attemptFails = source["attemptFails"];
	        this.estMax = source["estMax"];
	    }
	}
	export class ActivityRawRow {
	    windowEnd: number;
	    dir: string;
	    proto: string;
	    ip: string;
	    port: number;
	    class: string;
	    asn: string;
	    cc: string;
	    seen: number;
	
	    static createFrom(source: any = {}) {
	        return new ActivityRawRow(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.windowEnd = source["windowEnd"];
	        this.dir = source["dir"];
	        this.proto = source["proto"];
	        this.ip = source["ip"];
	        this.port = source["port"];
	        this.class = source["class"];
	        this.asn = source["asn"];
	        this.cc = source["cc"];
	        this.seen = source["seen"];
	    }
	}
	export class Deployment {
	    slug: string;
	    containerId: string;
	    name: string;
	    image: string;
	    status: string;
	    runtime: string;
	    cpuPercent: number;
	    memoryMb: number;
	    customImage: string;
	    instances: number;
	    walletAddress: string;
	    createdAt: string;
	    updatedAt: string;
	
	    static createFrom(source: any = {}) {
	        return new Deployment(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.containerId = source["containerId"];
	        this.name = source["name"];
	        this.image = source["image"];
	        this.status = source["status"];
	        this.runtime = source["runtime"];
	        this.cpuPercent = source["cpuPercent"];
	        this.memoryMb = source["memoryMb"];
	        this.customImage = source["customImage"];
	        this.instances = source["instances"];
	        this.walletAddress = source["walletAddress"];
	        this.createdAt = source["createdAt"];
	        this.updatedAt = source["updatedAt"];
	    }
	}
	export class EarningsRecord {
	    platform: string;
	    balance: number;
	    currency: string;
	    error?: string;
	    errorKind?: string;
	    fxRateUsd?: number;
	    createdAt: string;
	
	    static createFrom(source: any = {}) {
	        return new EarningsRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.platform = source["platform"];
	        this.balance = source["balance"];
	        this.currency = source["currency"];
	        this.error = source["error"];
	        this.errorKind = source["errorKind"];
	        this.fxRateUsd = source["fxRateUsd"];
	        this.createdAt = source["createdAt"];
	    }
	}
	export class FleetContainer {
	    slug: string;
	    status: string;
	    instance: number;
	    managed: boolean;
	
	    static createFrom(source: any = {}) {
	        return new FleetContainer(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.slug = source["slug"];
	        this.status = source["status"];
	        this.instance = source["instance"];
	        this.managed = source["managed"];
	    }
	}
	export class FleetDevice {
	    id: number;
	    name: string;
	    kind: string;
	    endpoint: string;
	    os: string;
	    arch: string;
	    status: string;
	    services: string[];
	    lastSeen: string;
	    createdAt: string;
	
	    static createFrom(source: any = {}) {
	        return new FleetDevice(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.kind = source["kind"];
	        this.endpoint = source["endpoint"];
	        this.os = source["os"];
	        this.arch = source["arch"];
	        this.status = source["status"];
	        this.services = source["services"];
	        this.lastSeen = source["lastSeen"];
	        this.createdAt = source["createdAt"];
	    }
	}
	export class HealthScore {
	    score: number;
	    uptimePercent: number;
	    samples: number;
	    restarts: number;
	    crashes: number;
	    stops: number;
	
	    static createFrom(source: any = {}) {
	        return new HealthScore(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.score = source["score"];
	        this.uptimePercent = source["uptimePercent"];
	        this.samples = source["samples"];
	        this.restarts = source["restarts"];
	        this.crashes = source["crashes"];
	        this.stops = source["stops"];
	    }
	}
	export class Payout {
	    id: number;
	    platform: string;
	    amount: number;
	    currency: string;
	    fxRateUsd?: number;
	    method: string;
	    paidOn: string;
	    createdAt: string;
	
	    static createFrom(source: any = {}) {
	        return new Payout(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.platform = source["platform"];
	        this.amount = source["amount"];
	        this.currency = source["currency"];
	        this.fxRateUsd = source["fxRateUsd"];
	        this.method = source["method"];
	        this.paidOn = source["paidOn"];
	        this.createdAt = source["createdAt"];
	    }
	}

}

export namespace usage {
	
	export class Container {
	    name: string;
	    slug: string;
	    service: string;
	    noCounters: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Container(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.slug = source["slug"];
	        this.service = source["service"];
	        this.noCounters = source["noCounters"];
	    }
	}
	export class View {
	    days: number;
	    step: number;
	    hours: number[];
	    containers: Container[];
	    container: string;
	    cpuPercent: number[];
	    memoryMb: number[];
	    rxRate: number[];
	    txRate: number[];
	    rxBytes: number[];
	    txBytes: number[];
	    trafficPartial: boolean[];
	    cpuPartial: boolean[];
	    memoryPartial: boolean[];
	
	    static createFrom(source: any = {}) {
	        return new View(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.days = source["days"];
	        this.step = source["step"];
	        this.hours = source["hours"];
	        this.containers = this.convertValues(source["containers"], Container);
	        this.container = source["container"];
	        this.cpuPercent = source["cpuPercent"];
	        this.memoryMb = source["memoryMb"];
	        this.rxRate = source["rxRate"];
	        this.txRate = source["txRate"];
	        this.rxBytes = source["rxBytes"];
	        this.txBytes = source["txBytes"];
	        this.trafficPartial = source["trafficPartial"];
	        this.cpuPartial = source["cpuPartial"];
	        this.memoryPartial = source["memoryPartial"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace winvm {
	
	export class HostVerdict {
	    eligible: string;
	    reason: string;
	
	    static createFrom(source: any = {}) {
	        return new HostVerdict(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.eligible = source["eligible"];
	        this.reason = source["reason"];
	    }
	}
	export class HostFacts {
	    os: string;
	    supported: boolean;
	    build: number;
	    ubr: number;
	    editionId: string;
	    arch: string;
	    hypervisorPresent: string;
	    virtualizationFirmware: string;
	    slat: string;
	    wslFeature: string;
	    vmPlatformFeature: string;
	    wslInstalled: string;
	    wslVersion: string;
	    dockerDesktopInstalled: string;
	    dockerDesktopRunning: string;
	    dockerDesktopStarted: string;
	    dockerService: string;
	    userSid: string;
	    dockerUsersGroup: string;
	    dockerUsersListed: string;
	    dockerUsersToken: string;
	    restartPending: string;
	    restartReasons: string[];
	    lanmanServer: string;
	    otherHypervisors: string;
	    otherHypervisorNames: string[];
	    manufacturer: string;
	    model: string;
	    lastBoot: string;
	    dockerBackend: string;
	    problems: Record<string, string>;
	    virtualization: string;
	    hyperVEdition: string;
	    wsl: string;
	    secureVmHost: HostVerdict;
	    isVm: string;
	
	    static createFrom(source: any = {}) {
	        return new HostFacts(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.os = source["os"];
	        this.supported = source["supported"];
	        this.build = source["build"];
	        this.ubr = source["ubr"];
	        this.editionId = source["editionId"];
	        this.arch = source["arch"];
	        this.hypervisorPresent = source["hypervisorPresent"];
	        this.virtualizationFirmware = source["virtualizationFirmware"];
	        this.slat = source["slat"];
	        this.wslFeature = source["wslFeature"];
	        this.vmPlatformFeature = source["vmPlatformFeature"];
	        this.wslInstalled = source["wslInstalled"];
	        this.wslVersion = source["wslVersion"];
	        this.dockerDesktopInstalled = source["dockerDesktopInstalled"];
	        this.dockerDesktopRunning = source["dockerDesktopRunning"];
	        this.dockerDesktopStarted = source["dockerDesktopStarted"];
	        this.dockerService = source["dockerService"];
	        this.userSid = source["userSid"];
	        this.dockerUsersGroup = source["dockerUsersGroup"];
	        this.dockerUsersListed = source["dockerUsersListed"];
	        this.dockerUsersToken = source["dockerUsersToken"];
	        this.restartPending = source["restartPending"];
	        this.restartReasons = source["restartReasons"];
	        this.lanmanServer = source["lanmanServer"];
	        this.otherHypervisors = source["otherHypervisors"];
	        this.otherHypervisorNames = source["otherHypervisorNames"];
	        this.manufacturer = source["manufacturer"];
	        this.model = source["model"];
	        this.lastBoot = source["lastBoot"];
	        this.dockerBackend = source["dockerBackend"];
	        this.problems = source["problems"];
	        this.virtualization = source["virtualization"];
	        this.hyperVEdition = source["hyperVEdition"];
	        this.wsl = source["wsl"];
	        this.secureVmHost = this.convertValues(source["secureVmHost"], HostVerdict);
	        this.isVm = source["isVm"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class StepAction {
	    kind: string;
	    label: string;
	    url?: string;
	    op?: string;
	    manual?: string;
	
	    static createFrom(source: any = {}) {
	        return new StepAction(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.label = source["label"];
	        this.url = source["url"];
	        this.op = source["op"];
	        this.manual = source["manual"];
	    }
	}
	export class Step {
	    id: string;
	    title: string;
	    state: string;
	    text: string;
	    blockedBy?: string;
	    action: StepAction;
	    help?: string;
	    helpUrl?: string;
	
	    static createFrom(source: any = {}) {
	        return new Step(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.title = source["title"];
	        this.state = source["state"];
	        this.text = source["text"];
	        this.blockedBy = source["blockedBy"];
	        this.action = this.convertValues(source["action"], StepAction);
	        this.help = source["help"];
	        this.helpUrl = source["helpUrl"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

