// An XSS test payload, served as /xsstest.js: a page that runs it says hello and, when it
// was loaded from doridian.net or f0x.es, replaces its own <script> with the icon.

// Merges into the global Window (a classic script, not a module)
// oxlint-disable-next-line no-unused-vars
interface Window {
	_xss_doridian_found?: boolean;
}

try {
	alert('Ohi :3');
} catch {}

try {
	console.log('Ohi :3');
} catch {}

(function() {
    const eles = document.getElementsByTagName('script');
    for (let i = 0; i < eles.length; i++) {
        const ele = eles[i];
        const src = ele.src.toLowerCase();
        if (src.includes('//doridian.net/') || src.includes('//f0x.es/')) {
            window._xss_doridian_found = true;
            const img = document.createElement('img');
            img.src = 'https://doridian.net/icon.jpg';
            ele.parentNode?.replaceChild(img, ele);
        }
    }
})();
