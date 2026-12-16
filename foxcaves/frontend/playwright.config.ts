import { defineConfig, devices } from '@playwright/test';

// eslint-disable-next-line import-x/no-default-export
export default defineConfig({
    testDir: 'test',
    // Run all tests in parallel.
    fullyParallel: true,
    // Fail the build on CI if you accidentally left test.only in the source code.
    forbidOnly: !!process.env.CI,
    // Retry once
    retries: 1,
    // Reporter to use
    reporter: process.env.CI ? 'github' : 'list',
    timeout: 30 * 1000,
    use: {
        // Base URL to use in actions like `await page.goto('/')`.
        baseURL: 'http://app.foxcaves:8080',
        // Collect trace when retrying the failed test.
        trace: 'on-first-retry',
        screenshot: 'only-on-failure',
        video: 'retain-on-failure',
    },
    // Configure projects for major browsers.
    projects: [
        {
            name: 'chromium',
            use: { ...devices['Desktop Chrome'] },
        },
    ],
    // Run your local dev server before starting the tests.
    webServer: {
        command: "cd .. && nix run '.#foxCaves.dev.stack'",
        url: 'http://app.foxcaves:8080',
        reuseExistingServer: true,
    },
});
