import assert from 'node:assert';
import { Page } from '@playwright/test';
import { testGuest, testLoggedIn } from './fixtures';
import { apiRequestData, doLoginPage, randomID, waitForToast } from './utilities';

async function createLink(page: Page) {
    const linkUrl = `http://app.foxcaves:8080?${randomID()}`;
    await page.locator('.btn-primary').getByText('Create new link', { exact: true }).click();
    await page.locator('input[name="createLink"]').fill(linkUrl);
    await page.locator('.btn-primary').getByText('Create', { exact: true }).click();
    await waitForToast(page, 'Created link');
    await linkLocator(linkUrl, page).waitFor();
    return linkUrl;
}

function linkLocator(linkUrl: string, page: Page) {
    return page.locator('tr', { has: page.locator('td', { has: page.locator(`a[href="${linkUrl}"]`) }) });
}

testLoggedIn('Links page', async ({ page }) => {
    await page.goto('http://app.foxcaves:8080/links');
    await page.waitForSelector('text="Refresh"');
});

testLoggedIn('Create link', async ({ page }) => {
    await page.goto('http://app.foxcaves:8080/links');
    const linkUrl = await createLink(page);
    const link = linkLocator(linkUrl, page);
    const url = await link.locator('a').nth(0).getAttribute('href');
    assert.ok(url);
    assert.ok(url.includes('http://cdn.foxcaves:8080'));

    await page.goto(url);
    await page.waitForURL(linkUrl);
});

testLoggedIn('Delete link', async ({ page }) => {
    await page.goto('http://app.foxcaves:8080/links');
    const linkUrl = await createLink(page);
    const link = linkLocator(linkUrl, page);
    await link.locator('.btn-danger').getByText('Delete', { exact: true }).click();
    await page.locator('.btn-primary').getByText('Yes', { exact: true }).click();
    await waitForToast(page, 'Deleted link');

    await link.waitFor({
        state: 'detached',
    });
});

testGuest('Can not delete links of other users', async ({ browser }) => {
    const ownerPage = await browser.newPage({ storageState: undefined });
    const owner = await doLoginPage(ownerPage);
    const otherPage = await browser.newPage({ storageState: undefined });
    const other = await doLoginPage(otherPage);

    const createdResp = await ownerPage.request.post(
        'http://app.foxcaves:8080/api/v1/links',
        apiRequestData(owner, { target: `http://app.foxcaves:8080?${randomID()}` }),
    );
    assert.ok(createdResp.ok());
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    const link = (await createdResp.json()) as { id: string };

    const deletionResp = await otherPage.request.delete(
        `http://app.foxcaves:8080/api/v1/links/${link.id}`,
        apiRequestData(other),
    );
    assert.strictEqual(deletionResp.status(), 403);

    const ownerResp = await ownerPage.request.get(
        `http://app.foxcaves:8080/api/v1/links/${link.id}`,
        apiRequestData(owner),
    );
    assert.ok(ownerResp.ok());

    await otherPage.close();
    await ownerPage.close();
});
