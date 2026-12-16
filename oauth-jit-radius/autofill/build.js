const JSZip = require('jszip');
const fs = require('fs/promises');
const path = require('path');
const consts = require('constants');

function fixupZipName(name) {
    return name.toLowerCase().replaceAll(' ', '_');
}

async function main() {
    await fs.mkdir('dist');

    const zip = new JSZip();

    const addFile = async (file, root = zip) => {
        const data = await fs.readFile(file);
        root.file(path.basename(file), data);
    };

    const addDir = async (dirpath, root = zip, recursive = true) => {
        for (const file of await fs.readdir(dirpath, { withFileTypes: true })) {
            if (file.isDirectory()) {
                const dirRoot = root.folder(file.name);
                if (recursive) {
                    await addDir(`${dirpath}/${file.name}`, dirRoot, recursive);
                }
                continue;
            }
            await addFile(`${dirpath}/${file.name}`, root);
        }
    };

    await addDir('src');
    await addDir('icons', zip.folder('icons'));
    await addFile('package-lock.json');
    await addFile('package.json');

    const packageJson = JSON.parse(await fs.readFile('package.json'));
    const manifestJson = JSON.parse(await fs.readFile('manifest.json'));
    manifestJson.version = packageJson.version;
    zip.file('manifest.json', JSON.stringify(manifestJson));

    const outFile = await fs.open(`dist/${fixupZipName(manifestJson.name)}-${manifestJson.version}.zip`, 'w');
    const stream = await zip.generateNodeStream();
    await new Promise(resolve => {
        stream
            .pipe(outFile, {
                end: false,
            })
            .on('finish', resolve);
    });
    await outFile.close();
}

main()
.then(() => {
    console.info('main() done');
})
.catch(e => {
    console.error('main() error', e);
});
