// The credentials page's copy buttons. esbuild bundles it into
// pkg/oauth/static/credentials.js, which the server embeds.

function waitFrame(): Promise<void> {
    return new Promise((resolve) => {
        requestAnimationFrame(() => resolve());
    });
}

async function copyInt(element: Element): Promise<void> {
    try {
        const valueElement = element.querySelector<HTMLElement>('.copyvalue');
        const value = valueElement?.dataset.value;
        if (!value) {
            throw new Error('No value to copy');
        }

        await navigator.clipboard.writeText(value);
        await waitFrame();
        element.classList.remove('copydone');
        await waitFrame();
        element.classList.add('copydone');
    } catch (err) {
        console.error('Failed to copy', err);
        alert(`Failed to copy: ${String(err)}`);
    }
}

function addElementInt(element: Element): void {
    element.addEventListener('click', () => {
        void copyInt(element);
    });
}

// Loaded with defer, so the page is parsed by now
document.querySelectorAll('.copyable').forEach(addElementInt);
