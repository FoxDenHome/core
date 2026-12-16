/* eslint-disable @typescript-eslint/no-unsafe-type-assertion */
import assert from 'node:assert';
import { readFile } from 'node:fs/promises';
import { Page } from '@playwright/test';
import { testLoggedIn } from './fixtures';
import { randomID } from './utilities';

interface ShareXConfig {
    RequestMethod: string;
    RequestURL: string;
    Headers: Record<string, string>;
    Body: string;
    Parameters?: Record<string, string>;
    Arguments?: Record<string, string>;
    URL: string;
}

async function downloadPreset(page: Page, button: string): Promise<{ fileName: string; sxcu: ShareXConfig }> {
    await page.goto('http://app.foxcaves:8080/account');
    const downloadPromise = page.waitForEvent('download');
    await page.getByRole('button', { name: button }).click();
    const download = await downloadPromise;
    const sxcu = JSON.parse(await readFile(await download.path(), 'utf8')) as ShareXConfig;
    return { fileName: download.suggestedFilename(), sxcu };
}

testLoggedIn('ShareX file uploader preset uploads a file', async ({ page }) => {
    const { fileName, sxcu } = await downloadPreset(page, 'ShareX file uploader');
    assert.strictEqual(fileName, 'foxCaves.sxcu');
    assert.strictEqual(sxcu.Body, 'Binary');
    assert.strictEqual(sxcu.URL, '{json:direct_url}');
    assert.deepStrictEqual(sxcu.Parameters, { name: '{filename}' });

    // What ShareX sends: the file as the body, its name in the query
    const name = `preset-${randomID()}.txt`;
    const response = await page.request.fetch(`${sxcu.RequestURL}?name=${encodeURIComponent(name)}`, {
        method: sxcu.RequestMethod,
        headers: sxcu.Headers,
        data: Buffer.from('uploaded through the ShareX preset'),
    });
    assert.ok(response.ok(), await response.text());
    const file = (await response.json()) as { name: string; direct_url: string };
    assert.strictEqual(file.name, name);
    assert.ok(file.direct_url.startsWith('http://cdn.foxcaves:8080/'));
});

testLoggedIn('ShareX URL shortener preset shortens a link', async ({ page }) => {
    const { fileName, sxcu } = await downloadPreset(page, 'ShareX URL shortener');
    assert.strictEqual(fileName, 'foxCaves URL.sxcu');
    assert.strictEqual(sxcu.Body, 'FormURLEncoded');
    assert.strictEqual(sxcu.URL, '{json:url}');
    assert.deepStrictEqual(sxcu.Arguments, { target: '{input}' });

    // What ShareX sends: the arguments as a urlencoded form
    const target = `http://app.foxcaves:8080?${randomID()}`;
    const response = await page.request.fetch(sxcu.RequestURL, {
        method: sxcu.RequestMethod,
        headers: sxcu.Headers,
        form: { target },
    });
    assert.ok(response.ok(), await response.text());
    const link = (await response.json()) as { target: string; url: string };
    assert.strictEqual(link.target, target);
    assert.ok(link.url.startsWith('http://cdn.foxcaves:8080/'));
});
