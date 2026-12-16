import { UserDetailsModel } from '../models/user';
import { config } from './config';

// ShareX custom uploaders (.sxcu): https://getsharex.com/docs/custom-uploader
// They carry the user's own API key, so ShareX can upload as them right away.

type ShareXConfig = Record<string, unknown>;

function basicAuth(user: UserDetailsModel): string {
    const encoder = new TextEncoder();
    const bytes = encoder.encode(`${user.username}:${user.api_key}`);
    return `Basic ${btoa(String.fromCodePoint(...bytes))}`;
}

function uploaderName(suffix: string): string {
    const { host } = new URL(config.urls.app);
    return `foxCaves${suffix} (${host})`;
}

export function shareXFileUploader(user: UserDetailsModel): ShareXConfig {
    return {
        Version: '15.0.0',
        Name: uploaderName(''),
        DestinationType: 'ImageUploader, TextUploader, FileUploader',
        RequestMethod: 'POST',
        RequestURL: `${config.urls.app}/api/v1/files`,
        Parameters: {
            name: '{filename}',
        },
        Headers: {
            Authorization: basicAuth(user),
        },
        Body: 'Binary',
        URL: '{json:direct_url}',
        ThumbnailURL: '{json:thumbnail_url}',
        ErrorMessage: '{json:error}',
    };
}

export function shareXLinkShortener(user: UserDetailsModel): ShareXConfig {
    return {
        Version: '15.0.0',
        Name: uploaderName(' URL'),
        DestinationType: 'URLShortener',
        RequestMethod: 'POST',
        RequestURL: `${config.urls.app}/api/v1/links`,
        Headers: {
            Authorization: basicAuth(user),
        },
        Body: 'FormURLEncoded',
        Arguments: {
            target: '{input}',
        },
        URL: '{json:url}',
        ErrorMessage: '{json:error}',
    };
}

export function downloadShareXConfig(fileName: string, sxcu: ShareXConfig): void {
    const blob = new Blob([JSON.stringify(sxcu, undefined, 2)], { type: 'application/json' });
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.href = url;
    link.download = fileName;
    link.click();
    setTimeout(() => {
        URL.revokeObjectURL(url);
    }, 0);
}
