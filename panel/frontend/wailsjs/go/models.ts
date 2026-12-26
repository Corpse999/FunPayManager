export namespace accounts {
	
	export class Public {
	    id: string;
	    name: string;
	    user_agent: string;
	    proxy_enabled: boolean;
	    proxy_type: string;
	    proxy_host: string;
	    proxy_port: number;
	    has_proxy_auth: boolean;
	    enabled: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Public(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.user_agent = source["user_agent"];
	        this.proxy_enabled = source["proxy_enabled"];
	        this.proxy_type = source["proxy_type"];
	        this.proxy_host = source["proxy_host"];
	        this.proxy_port = source["proxy_port"];
	        this.has_proxy_auth = source["has_proxy_auth"];
	        this.enabled = source["enabled"];
	    }
	}

}

export namespace core {
	
	export class AccountStatus {
	    account_id: string;
	    state: string;
	    username: string;
	    balance: string;
	    active_sales: number;
	    active_purchases: number;
	    error: string;
	
	    static createFrom(source: any = {}) {
	        return new AccountStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.account_id = source["account_id"];
	        this.state = source["state"];
	        this.username = source["username"];
	        this.balance = source["balance"];
	        this.active_sales = source["active_sales"];
	        this.active_purchases = source["active_purchases"];
	        this.error = source["error"];
	    }
	}
	export class AutoRaiseDTO {
	    supported: boolean;
	    enabled: boolean;
	    games: number;
	    next_at: number;
	    raised_at: number;
	    checked_at: number;
	    error: string;
	
	    static createFrom(source: any = {}) {
	        return new AutoRaiseDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.supported = source["supported"];
	        this.enabled = source["enabled"];
	        this.games = source["games"];
	        this.next_at = source["next_at"];
	        this.raised_at = source["raised_at"];
	        this.checked_at = source["checked_at"];
	        this.error = source["error"];
	    }
	}
	export class ChatDTO {
	    id: number;
	    name: string;
	    last_message: string;
	    last_message_id: number;
	    unread: boolean;
	    time: string;
	    partner_id: number;
	
	    static createFrom(source: any = {}) {
	        return new ChatDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.last_message = source["last_message"];
	        this.last_message_id = source["last_message_id"];
	        this.unread = source["unread"];
	        this.time = source["time"];
	        this.partner_id = source["partner_id"];
	    }
	}
	export class OptionDTO {
	    value: string;
	    label: string;
	
	    static createFrom(source: any = {}) {
	        return new OptionDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.value = source["value"];
	        this.label = source["label"];
	    }
	}
	export class FieldDTO {
	    name: string;
	    label: string;
	    type: string;
	    value: string;
	    options: OptionDTO[];
	    required: boolean;
	    checked: boolean;
	    multiple: boolean;
	    values: string[];
	
	    static createFrom(source: any = {}) {
	        return new FieldDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.label = source["label"];
	        this.type = source["type"];
	        this.value = source["value"];
	        this.options = this.convertValues(source["options"], OptionDTO);
	        this.required = source["required"];
	        this.checked = source["checked"];
	        this.multiple = source["multiple"];
	        this.values = source["values"];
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
	export class LotDTO {
	    id: number;
	    title: string;
	    price: number;
	    price_text: string;
	    currency: string;
	    amount: number;
	    server: string;
	    side: string;
	    auto_delivery: boolean;
	    active: boolean;
	    node_id: number;
	    category: string;
	    is_chips: boolean;
	
	    static createFrom(source: any = {}) {
	        return new LotDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.title = source["title"];
	        this.price = source["price"];
	        this.price_text = source["price_text"];
	        this.currency = source["currency"];
	        this.amount = source["amount"];
	        this.server = source["server"];
	        this.side = source["side"];
	        this.auto_delivery = source["auto_delivery"];
	        this.active = source["active"];
	        this.node_id = source["node_id"];
	        this.category = source["category"];
	        this.is_chips = source["is_chips"];
	    }
	}
	export class LotFormDTO {
	    lot_id: number;
	    node_id: number;
	    fields: FieldDTO[];
	
	    static createFrom(source: any = {}) {
	        return new LotFormDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.lot_id = source["lot_id"];
	        this.node_id = source["node_id"];
	        this.fields = this.convertValues(source["fields"], FieldDTO);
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
	export class MessageDTO {
	    id: number;
	    chat_id: number;
	    author_id: number;
	    author: string;
	    text: string;
	    image_url: string;
	    time: string;
	    mine: boolean;
	    system: boolean;
	    review_order?: string;
	    stars?: number;
	
	    static createFrom(source: any = {}) {
	        return new MessageDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.chat_id = source["chat_id"];
	        this.author_id = source["author_id"];
	        this.author = source["author"];
	        this.text = source["text"];
	        this.image_url = source["image_url"];
	        this.time = source["time"];
	        this.mine = source["mine"];
	        this.system = source["system"];
	        this.review_order = source["review_order"];
	        this.stars = source["stars"];
	    }
	}
	
	export class OrderReviewDTO {
	    exists: boolean;
	    stars: number;
	    text: string;
	    hasReply: boolean;
	    lot: string;
	
	    static createFrom(source: any = {}) {
	        return new OrderReviewDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.exists = source["exists"];
	        this.stars = source["stars"];
	        this.text = source["text"];
	        this.hasReply = source["hasReply"];
	        this.lot = source["lot"];
	    }
	}
	export class RaiseResult {
	    ok: boolean;
	    message: string;
	    wait: number;
	
	    static createFrom(source: any = {}) {
	        return new RaiseResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.ok = source["ok"];
	        this.message = source["message"];
	        this.wait = source["wait"];
	    }
	}
	export class SaveLotResult {
	    ok: boolean;
	    message: string;
	    field_errors: Record<string, string>;
	
	    static createFrom(source: any = {}) {
	        return new SaveLotResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.ok = source["ok"];
	        this.message = source["message"];
	        this.field_errors = source["field_errors"];
	    }
	}
	export class TemplateDTO {
	    id: number;
	    title: string;
	    text: string;
	
	    static createFrom(source: any = {}) {
	        return new TemplateDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.title = source["title"];
	        this.text = source["text"];
	    }
	}
	export class UserStatusDTO {
	    online: boolean;
	    text: string;
	
	    static createFrom(source: any = {}) {
	        return new UserStatusDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.online = source["online"];
	        this.text = source["text"];
	    }
	}

}

export namespace nodeapi {
	
	export class UpdateStatus {
	    supported: boolean;
	    reason: string;
	    current: string;
	    state: string;
	    step: string;
	    version: string;
	    from: string;
	    error: string;
	    updated_at: number;
	
	    static createFrom(source: any = {}) {
	        return new UpdateStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.supported = source["supported"];
	        this.reason = source["reason"];
	        this.current = source["current"];
	        this.state = source["state"];
	        this.step = source["step"];
	        this.version = source["version"];
	        this.from = source["from"];
	        this.error = source["error"];
	        this.updated_at = source["updated_at"];
	    }
	}

}

export namespace panel {
	
	export class Account {
	    id: string;
	    name: string;
	    user_agent: string;
	    proxy_enabled: boolean;
	    proxy_type: string;
	    proxy_host: string;
	    proxy_port: number;
	    has_proxy_auth: boolean;
	    enabled: boolean;
	    server_id: string;
	    server_name: string;
	
	    static createFrom(source: any = {}) {
	        return new Account(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.user_agent = source["user_agent"];
	        this.proxy_enabled = source["proxy_enabled"];
	        this.proxy_type = source["proxy_type"];
	        this.proxy_host = source["proxy_host"];
	        this.proxy_port = source["proxy_port"];
	        this.has_proxy_auth = source["has_proxy_auth"];
	        this.enabled = source["enabled"];
	        this.server_id = source["server_id"];
	        this.server_name = source["server_name"];
	    }
	}
	export class AccountInput {
	    id: string;
	    name: string;
	    golden_key: string;
	    user_agent: string;
	    enabled: boolean;
	    proxy_enabled: boolean;
	    proxy_type: string;
	    proxy_host: string;
	    proxy_port: number;
	    proxy_username: string;
	    proxy_password: string;
	    clear_proxy_auth: boolean;
	    server_id: string;
	
	    static createFrom(source: any = {}) {
	        return new AccountInput(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.golden_key = source["golden_key"];
	        this.user_agent = source["user_agent"];
	        this.enabled = source["enabled"];
	        this.proxy_enabled = source["proxy_enabled"];
	        this.proxy_type = source["proxy_type"];
	        this.proxy_host = source["proxy_host"];
	        this.proxy_port = source["proxy_port"];
	        this.proxy_username = source["proxy_username"];
	        this.proxy_password = source["proxy_password"];
	        this.clear_proxy_auth = source["clear_proxy_auth"];
	        this.server_id = source["server_id"];
	    }
	}
	export class LogEntry {
	    id: number;
	    ts: number;
	    account_id: string;
	    level: string;
	    source: string;
	    message: string;
	    server_id: string;
	    server_name: string;
	
	    static createFrom(source: any = {}) {
	        return new LogEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.ts = source["ts"];
	        this.account_id = source["account_id"];
	        this.level = source["level"];
	        this.source = source["source"];
	        this.message = source["message"];
	        this.server_id = source["server_id"];
	        this.server_name = source["server_name"];
	    }
	}
	export class MigrateResult {
	    moved: number;
	    errors: string[];
	
	    static createFrom(source: any = {}) {
	        return new MigrateResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.moved = source["moved"];
	        this.errors = source["errors"];
	    }
	}
	export class NotifySettings {
	    enabled: boolean;
	    messages: boolean;
	    orders: boolean;
	    failures: boolean;
	    plugins: boolean;
	    sound: boolean;
	    sound_name: string;
	
	    static createFrom(source: any = {}) {
	        return new NotifySettings(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.enabled = source["enabled"];
	        this.messages = source["messages"];
	        this.orders = source["orders"];
	        this.failures = source["failures"];
	        this.plugins = source["plugins"];
	        this.sound = source["sound"];
	        this.sound_name = source["sound_name"];
	    }
	}
	export class NotifyTarget {
	    view: string;
	    account_id: string;
	    chat_id: number;
	
	    static createFrom(source: any = {}) {
	        return new NotifyTarget(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.view = source["view"];
	        this.account_id = source["account_id"];
	        this.chat_id = source["chat_id"];
	    }
	}
	export class ServerInfo {
	    id: string;
	    name: string;
	    address: string;
	    state: string;
	    error: string;
	    version: string;
	    last_seen: number;
	    accounts: number;
	
	    static createFrom(source: any = {}) {
	        return new ServerInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.address = source["address"];
	        this.state = source["state"];
	        this.error = source["error"];
	        this.version = source["version"];
	        this.last_seen = source["last_seen"];
	        this.accounts = source["accounts"];
	    }
	}
	export class ServerSecret {
	    server: ServerInfo;
	    secret_key: string;
	    env: string;
	    compose: string;
	    image: string;
	    image_from_registry: boolean;
	    install_command: string;
	    install_config: string;
	
	    static createFrom(source: any = {}) {
	        return new ServerSecret(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.server = this.convertValues(source["server"], ServerInfo);
	        this.secret_key = source["secret_key"];
	        this.env = source["env"];
	        this.compose = source["compose"];
	        this.image = source["image"];
	        this.image_from_registry = source["image_from_registry"];
	        this.install_command = source["install_command"];
	        this.install_config = source["install_config"];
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
	export class Settings {
	    auto_lock_minutes: number;
	    notify: NotifySettings;
	
	    static createFrom(source: any = {}) {
	        return new Settings(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.auto_lock_minutes = source["auto_lock_minutes"];
	        this.notify = this.convertValues(source["notify"], NotifySettings);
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
	export class TabInfo {
	    server_id: string;
	    plugin_id: string;
	    id: string;
	    title: string;
	
	    static createFrom(source: any = {}) {
	        return new TabInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.server_id = source["server_id"];
	        this.plugin_id = source["plugin_id"];
	        this.id = source["id"];
	        this.title = source["title"];
	    }
	}

}

export namespace plugins {
	
	export class SettingOption {
	    value: string;
	    label: string;
	
	    static createFrom(source: any = {}) {
	        return new SettingOption(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.value = source["value"];
	        this.label = source["label"];
	    }
	}
	export class SettingField {
	    key: string;
	    label: string;
	    type: string;
	    default?: any;
	    options?: SettingOption[];
	    group?: string;
	
	    static createFrom(source: any = {}) {
	        return new SettingField(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.label = source["label"];
	        this.type = source["type"];
	        this.default = source["default"];
	        this.options = this.convertValues(source["options"], SettingOption);
	        this.group = source["group"];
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
	export class PluginInfo {
	    id: string;
	    name: string;
	    version: string;
	    author: string;
	    description: string;
	    permissions: string[];
	    net_hosts: string[];
	    settings: SettingField[];
	    enabled: boolean;
	    running: boolean;
	    error?: string;
	    needs_reapproval: boolean;
	
	    static createFrom(source: any = {}) {
	        return new PluginInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.version = source["version"];
	        this.author = source["author"];
	        this.description = source["description"];
	        this.permissions = source["permissions"];
	        this.net_hosts = source["net_hosts"];
	        this.settings = this.convertValues(source["settings"], SettingField);
	        this.enabled = source["enabled"];
	        this.running = source["running"];
	        this.error = source["error"];
	        this.needs_reapproval = source["needs_reapproval"];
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
	
	
	export class SettingView {
	    key: string;
	    label: string;
	    type: string;
	    default?: any;
	    options?: SettingOption[];
	    group?: string;
	    value: any;
	    has_value: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SettingView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.label = source["label"];
	        this.type = source["type"];
	        this.default = source["default"];
	        this.options = this.convertValues(source["options"], SettingOption);
	        this.group = source["group"];
	        this.value = source["value"];
	        this.has_value = source["has_value"];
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

export namespace updater {
	
	export class Info {
	    current: string;
	    latest: string;
	    hasUpdate: boolean;
	    canInstall: boolean;
	    reason: string;
	    publishedAt: string;
	    installed: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Info(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.current = source["current"];
	        this.latest = source["latest"];
	        this.hasUpdate = source["hasUpdate"];
	        this.canInstall = source["canInstall"];
	        this.reason = source["reason"];
	        this.publishedAt = source["publishedAt"];
	        this.installed = source["installed"];
	    }
	}
	export class NodeVersion {
	    version: string;
	    prerelease: boolean;
	    publishedAt: string;
	    relation: string;
	    abovePanel: boolean;
	
	    static createFrom(source: any = {}) {
	        return new NodeVersion(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.version = source["version"];
	        this.prerelease = source["prerelease"];
	        this.publishedAt = source["publishedAt"];
	        this.relation = source["relation"];
	        this.abovePanel = source["abovePanel"];
	    }
	}

}

