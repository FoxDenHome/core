// Recently played games (play.js keeps the list in this browser's localStorage)
const RECENT_KEY = 'foxden-emu-recent';

const SYSTEM_NAMES = {
    nes: 'NES', fds: 'Famicom Disk System', snes: 'SNES', megadrive: 'Mega Drive', megacd: 'Mega-CD',
    mastersystem: 'Master System', gamegear: 'Game Gear', sg1000: 'SG-1000', '32x': '32X',
    gb: 'Game Boy', gbc: 'Game Boy Color', gba: 'Game Boy Advance', pce: 'PC Engine', pcecd: 'PC Engine CD',
    ngp: 'Neo Geo Pocket', wswan: 'WonderSwan', lynx: 'Lynx', coleco: 'ColecoVision', vectrex: 'Vectrex',
    virtualboy: 'Virtual Boy', atari2600: 'Atari 2600', atari7800: 'Atari 7800', amiga: 'Amiga',
};

function load() {
    try {
        const list = JSON.parse(localStorage.getItem(RECENT_KEY) || '[]');
        // Only paths on this site (the list is ours, but stay defensive about what ends up in hrefs;
        // the player checks the origin of rom and bios again)
        const local = (p) => typeof p === 'string' && p.startsWith('/') && !p.startsWith('//');
        return Array.isArray(list) ? list.filter((g) => local(g?.rom) && (g.bios === undefined || local(g.bios))) : [];
    } catch {
        return [];
    }
}

function save(list) {
    localStorage.setItem(RECENT_KEY, JSON.stringify(list));
}

function el(tag, props = {}, ...children) {
    const e = Object.assign(document.createElement(tag), props);
    e.append(...children);
    return e;
}

function render() {
    const list = load();
    const grid = document.getElementById('games');
    grid.replaceChildren();
    document.getElementById('empty').hidden = list.length > 0;
    for (const game of list) {
        const bios = game.bios ? `&bios=${encodeURIComponent(game.bios)}` : '';
        const play = `./?system=${encodeURIComponent(game.system)}&rom=${encodeURIComponent(game.rom)}${bios}`;
        const art = el('img', { className: 'boxart', alt: '', loading: 'lazy', decoding: 'async', src: `${game.rom}?thumb=small` });
        art.addEventListener('error', () => art.remove());
        const remove = el('button', { type: 'button', className: 'remove', title: 'Remove from this list', textContent: '✕' });
        remove.addEventListener('click', (ev) => {
            ev.preventDefault();
            save(load().filter((g) => g.rom !== game.rom));
            render();
        });
        const when = new Date(game.time).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
        const folder = game.rom.replace(/[^/]*$/, '');
        grid.append(el('div', { className: 'tile' },
            el('a', { className: 'tile-link', href: play, title: `${game.name}\n${when}` },
                el('span', { className: 'tile-art' }, el('span', { className: 'placeholder', textContent: '🎮' }), art,
                    el('span', { className: 'system', textContent: SYSTEM_NAMES[game.system] || game.system })),
                el('span', { className: 'tile-name', textContent: game.name })),
            el('a', { className: 'folder', href: folder, title: 'Open the folder', textContent: 'Folder' }),
            remove));
    }
}

render();
