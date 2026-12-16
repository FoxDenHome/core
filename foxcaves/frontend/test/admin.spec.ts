import assert from 'node:assert';
import { expect } from '@playwright/test';
import { testGuest } from './fixtures';
import { apiRequestData, doLoginPage, randomID, waitForToast } from './utilities';

testGuest('Admin can ban, approve and inspect users', async ({ browser }) => {
    const userPage = await browser.newPage({ storageState: undefined });
    const user = await doLoginPage(userPage);

    const adminPage = await browser.newPage({ storageState: undefined });
    await doLoginPage(adminPage, undefined, true);

    await adminPage.goto('http://app.foxcaves:8080/admin/users');
    await adminPage.getByRole('tab', { name: 'All' }).click();
    await adminPage.getByLabel('Search users').fill(user.username);
    await adminPage.getByRole('button', { name: 'Search' }).click();

    const row = adminPage.locator('tr', { hasText: user.username });
    await row.getByText('Approved', { exact: true }).waitFor();

    await row.getByRole('button', { name: 'Ban' }).click();
    await adminPage.getByRole('button', { name: 'Yes' }).click();
    await waitForToast(adminPage, `Banned user "${user.username}"`);
    await row.getByText('Not approved', { exact: true }).waitFor();

    const bannedResp = await userPage.request.get('http://app.foxcaves:8080/api/v1/users/self/details');
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    const bannedUser = (await bannedResp.json()) as { approved: boolean; active: boolean };
    assert.strictEqual(bannedUser.approved, false);
    assert.strictEqual(bannedUser.active, false);

    const bannedLinkResp = await userPage.request.post(
        'http://app.foxcaves:8080/api/v1/links',
        apiRequestData(user, { target: `http://app.foxcaves:8080?${randomID()}` }),
    );
    assert.strictEqual(bannedLinkResp.status(), 403);

    await row.getByRole('button', { name: 'Approve' }).click();
    await waitForToast(adminPage, `Approved user "${user.username}"`);
    await row.getByText('Approved', { exact: true }).waitFor();

    await row.getByRole('button', { name: 'Inspect uploads' }).click();
    await adminPage.getByText('This user has no uploads.').waitFor();

    await adminPage.close();
    await userPage.close();
});

testGuest('Non-admins can not access user administration', async ({ browser }) => {
    const userPage = await browser.newPage({ storageState: undefined });
    const user = await doLoginPage(userPage);

    await userPage.goto('http://app.foxcaves:8080/admin/users');
    await userPage.locator(`text="Welcome, ${user.username}!"`).waitFor();
    await expect(userPage).toHaveURL('http://app.foxcaves:8080/');
    await expect(userPage.getByRole('link', { name: 'Users' })).toHaveCount(0);

    const resp = await userPage.request.get('http://app.foxcaves:8080/api/v1/users');
    assert.strictEqual(resp.status(), 403);

    await userPage.close();
});
