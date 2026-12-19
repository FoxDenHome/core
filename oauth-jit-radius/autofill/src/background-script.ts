import { errorMessage, type CachedCredentials, type Credentials, type Message } from './messages';

interface PendingAuth {
    window?: browser.windows.Window;
    tab?: browser.tabs.Tab;
    timeout?: ReturnType<typeof setTimeout>;
    promise?: Promise<CachedCredentials>;
    resolve?: (credentials: Credentials) => void;
    reject?: (error: unknown) => void;
}

let credentialsCache: CachedCredentials | undefined = undefined;
let pendingAuthInfo: PendingAuth | undefined = undefined;

const RADIUS_ROOT_URL = 'https://radius.auth.foxden.network';

browser.scripting.registerContentScripts([
    {
        id: 'autofiller',
        matches: [
            '*://ups-rack.foxden.network/login',
            '*://ups-rack.foxden.network/login?*',
            '*://ups-dori-office.foxden.network/login.html',
            '*://ats-rack.foxden.network/login.html',
            '*://bengalfox-ipmi.foxden.network/',
        ],
        allFrames: true,
        js: ['autofiller.js'],
    },
]).then(() => {
    console.log('Content scripts registered!');
}).catch((error: unknown) => {
    console.error('Error registering content scripts', error);
});

async function fetchCredentials(): Promise<CachedCredentials | undefined> {
    if (credentialsCache && (credentialsCache.expiryDate.getTime() - Date.now()) > 60_000) {
        return credentialsCache;
    }

    if (pendingAuthInfo) {
        return pendingAuthInfo.promise;
    }

    const info: PendingAuth = {};
    pendingAuthInfo = info;

    info.window = await browser.windows.create({
        url: `${RADIUS_ROOT_URL}/login`,
        type: 'popup',
    });
    info.tab = info.window.tabs?.[0];
    info.timeout = setTimeout(() => {
        info.reject?.(new Error('Timeout while waiting for credentials'));
    }, 60_000);

    info.promise = new Promise<Credentials>((resolve, reject) => {
        info.resolve = resolve;
        info.reject = reject;
    }).then((credentials) => {
        const cached: CachedCredentials = { ...credentials, expiryDate: new Date(credentials.expiry ?? NaN) };
        credentialsCache = cached;
        return cached;
    }).finally(() => {
        clearTimeout(info.timeout);
        const windowId = info.window?.id;
        if (windowId !== undefined) {
            browser.windows.remove(windowId).catch((error: unknown) => {
                console.error(`Failed to close window: ${errorMessage(error)}`);
            });
        }
        pendingAuthInfo = undefined;
    });

    return info.promise;
}

browser.tabs.onUpdated.addListener((_, __, tabInfo) => {
    if (!pendingAuthInfo || !pendingAuthInfo.tab || pendingAuthInfo.tab.id !== tabInfo.id || tabInfo.id === undefined) {
        return;
    }

    if (tabInfo.status !== 'complete' || !tabInfo.url?.startsWith(`${RADIUS_ROOT_URL}/redirect?`)) {
        return;
    }
    browser.scripting.executeScript({
        target: { tabId: tabInfo.id },
        files: ['radius-grab.js'],
    }).catch((error: unknown) => {
        if (pendingAuthInfo) {
            pendingAuthInfo.reject?.(error);
        }
    });
}, {
    properties: ['url', 'status'],
});

browser.tabs.onRemoved.addListener((tabId) => {
    if (pendingAuthInfo && pendingAuthInfo.tab && pendingAuthInfo.tab.id === tabId) {
        pendingAuthInfo.tab = undefined;
        pendingAuthInfo.reject?.(new Error('Tab closed before credentials could be fetched'));
    }
});

browser.runtime.onMessage.addListener((message: Message, _, sendResponse: (response: Credentials | undefined) => void) => {
    if (message.command === 'fetch-credentials') {
        fetchCredentials().catch((error: unknown): Credentials => {
            return { error: errorMessage(error) };
        }).then((credentials) => {
            sendResponse(credentials);
        });
        return true;
    } else if (message.command === 'submit-credentials') {
        if (!pendingAuthInfo) {
            return;
        }

        if (message.error) {
            pendingAuthInfo.reject?.(new Error(message.error));
            return;
        }
        pendingAuthInfo.resolve?.(message.credentials);
    }
    return;
});
