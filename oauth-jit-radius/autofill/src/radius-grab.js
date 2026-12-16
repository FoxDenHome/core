'use strict';

(() => {
    function getCredentials() {
        try {
            return {
                username: document.getElementById('radius-username').dataset.value,
                password: document.getElementById('radius-password').dataset.value,
                expiry: document.getElementById('radius-expiry').dataset.value,
            };
        } catch (error) {
            return { error: error.message };
        }
    }

    browser.runtime.sendMessage({ command: 'submit-credentials', credentials: getCredentials() }).catch((error) => {
        console.error('Failed to send credentials', error);
    });
})();
