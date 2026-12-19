import { errorMessage, type Credentials, type Message } from './messages';

function fillField(element: HTMLInputElement, text: string | undefined): void {
    element.focus();
    element.value = text ?? '';
    element.dispatchEvent(new Event('input', { bubbles: true }));
    element.blur();
}

function doFill(credentials: Credentials, fieldHint: HTMLInputElement | undefined): void {
    let form: HTMLFormElement | null | undefined;
    let usernameField: HTMLInputElement | null | undefined;
    let passwordField: HTMLInputElement | null | undefined;
    if (fieldHint) {
        form = fieldHint.closest('form');
        if (fieldHint.type === 'password') {
            passwordField = fieldHint;
        } else if (fieldHint.type === 'text' || fieldHint.type === 'email') {
            usernameField = fieldHint;
        }
        console.log('Using field hint for autofill:', fieldHint, form, usernameField, passwordField);
    }

    if (!form) {
        form = document.querySelector('input[type="password"]')?.closest('form');
        if (!form) {
            throw new Error('No form found for autofill');
        }
    }

    if (!passwordField) {
        passwordField = form.querySelector<HTMLInputElement>('input[type="password"]');
        if (!passwordField) {
            throw new Error('No password field found for autofill');
        }
    }

    if (!usernameField) {
        usernameField = form.querySelector<HTMLInputElement>('input[type="text"], input[type="email"]');
        if (!usernameField) {
            throw new Error('No username field found for autofill');
        }
    }

    fillField(usernameField, credentials.username);
    fillField(passwordField, credentials.password);
}

async function triggerAutoFill(fieldHint: HTMLInputElement | undefined): Promise<void> {
    const message: Message = { command: 'fetch-credentials' };
    const credentials: Credentials = await browser.runtime.sendMessage(message);

    if (credentials.error) {
        throw new Error(credentials.error);
    }

    doFill(credentials, fieldHint);
}

console.debug('Trying to find password fields...');
const passwordFindInterval = setInterval(() => {
    const passwordFields = document.querySelectorAll('input[type="password"]');
    if (passwordFields.length < 1) {
        return;
    }

    clearInterval(passwordFindInterval);
    console.debug('Found', passwordFields.length, 'password fields');

    passwordFields.forEach((passwordField) => {
        passwordField.addEventListener('dblclick', async (event) => {
            try {
                await triggerAutoFill(event.target instanceof HTMLInputElement ? event.target : undefined);
            } catch (error) {
                console.error('Failed to fill credentials:', error);
                alert('Failed to fill credentials: ' + errorMessage(error));
            }
        });
    });
}, 1000);
