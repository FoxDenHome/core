// What the content scripts and the background script send each other.

// The credentials radius-grab reads off the credentials page, or why it couldn't
export interface Credentials {
    username?: string;
    password?: string;
    expiry?: string;
    error?: string;
}

export interface CachedCredentials extends Credentials {
    expiryDate: Date;
}

export type Message =
    | { command: 'fetch-credentials' }
    | { command: 'submit-credentials'; credentials: Credentials; error?: string };

export function errorMessage(error: unknown): string {
    return error instanceof Error ? error.message : String(error);
}
