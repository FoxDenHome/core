import { errorMessage, type Credentials, type Message } from './messages';

function dataValue(id: string): string | undefined {
    const element = document.getElementById(id);
    if (!element) {
        throw new Error(`No #${id} on the page`);
    }
    return element.dataset.value;
}

function getCredentials(): Credentials {
    try {
        return {
            username: dataValue('radius-username'),
            password: dataValue('radius-password'),
            expiry: dataValue('radius-expiry'),
        };
    } catch (error) {
        return { error: errorMessage(error) };
    }
}

const message: Message = { command: 'submit-credentials', credentials: getCredentials() };
browser.runtime.sendMessage(message).catch((error: unknown) => {
    console.error('Failed to send credentials', error);
});
