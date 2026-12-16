'use strict';

let credentialsCache = undefined;
let pendingAuthInfo = undefined;

const RADIUS_ROOT_URL = 'https://radius.auth.foxden.network';

browser.scripting.registerContentScripts([
    {
        id: "autofiller",
        matches: [
            "*://ups-rack.foxden.network/login",
            "*://ups-rack.foxden.network/login?*",
            "*://ups-dori-office.foxden.network/login.html",
            "*://ats-rack.foxden.network/login.html",
            "*://bengalfox-ipmi.foxden.network/",
        ],
        allFrames: true,
        js: ["autofiller.js"]
    }
]).then(() => {
    console.log('Content scripts registered!');
}).catch((error) => {
    console.error('Error registering content scripts', error);
});

async function fetchCredentials() {
    if (credentialsCache && (credentialsCache.expiryDate - (new Date())) > 60_000) {
        return credentialsCache;
    }

    if (pendingAuthInfo) {
        return pendingAuthInfo.promise;
    }

    pendingAuthInfo = {};

    pendingAuthInfo.window = await browser.windows.create({
        url: `${RADIUS_ROOT_URL}/login`,
        type: 'popup',
    });
    pendingAuthInfo.tab = pendingAuthInfo.window.tabs[0];
    pendingAuthInfo.timeout = setTimeout(() => {
        pendingAuthInfo.reject(new Error('Timeout while waiting for credentials'));
    }, 60_000);

    pendingAuthInfo.promise = new Promise((resolve, reject) => {
        pendingAuthInfo.resolve = resolve;
        pendingAuthInfo.reject = reject;
    }).then((credentials) => {
        credentials.expiryDate = new Date(credentials.expiry);
        credentialsCache = credentials;
        return credentials;
    }).finally(() => {
        clearTimeout(pendingAuthInfo.timeout);
        if (pendingAuthInfo.window) {
            browser.windows.remove(pendingAuthInfo.window.id).catch((error) => {
                console.error(`Failed to close window: ${error.message}`);
            });
        }
        pendingAuthInfo = undefined;
    });

    return pendingAuthInfo.promise;
}

browser.tabs.onUpdated.addListener((_, __, tabInfo) => {
    if (!pendingAuthInfo || !pendingAuthInfo.tab || pendingAuthInfo.tab.id !== tabInfo.id) {
        return;
    }

    if (tabInfo.status !== 'complete' || !tabInfo.url.startsWith(`${RADIUS_ROOT_URL}/redirect?`)) {
        return;
    }
    browser.scripting.executeScript({
        target: { tabId: tabInfo.id },
        files: ['radius-grab.js'],
    }).catch((error) => {
        if (pendingAuthInfo) {
            pendingAuthInfo.reject(error);
        }
    });
}, {
    properties: ['url', 'status'],
});

browser.tabs.onRemoved.addListener((tabId) => {
    if (pendingAuthInfo && pendingAuthInfo.tab && pendingAuthInfo.tab.id === tabId) {
        pendingAuthInfo.tab = undefined;
        pendingAuthInfo.reject(new Error('Tab closed before credentials could be fetched'));
    }
});

browser.runtime.onMessage.addListener((message, _, sendResponse) => {
    if (message.command === 'fetch-credentials') {
        fetchCredentials().catch((error) => {
            return { error: error.message };
        }).then((credentials) => {
            sendResponse(credentials);
        });
        return true;
    } else if (message.command === 'submit-credentials') {
        if (!pendingAuthInfo) {
            return;
        }

        if (message.error) {
            pendingAuthInfo.reject(new Error(message.error));
            return;
        }
        pendingAuthInfo.resolve(message.credentials);
    }
});
