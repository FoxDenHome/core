// Builds the extension into dist/<name>-<version>.zip: the scripts bundled by esbuild,
// the icons and the manifest, plus the TypeScript sources they come from (for review).
// Run with `npm run build`, which type-checks first; node runs this file as is.
import * as esbuild from 'esbuild';
import JSZip from 'jszip';
import { createWriteStream } from 'node:fs';
import * as fs from 'node:fs/promises';
import * as path from 'node:path';

const ENTRY_POINTS = ['src/background-script.ts', 'src/autofiller.ts', 'src/radius-grab.ts'];

interface Manifest {
    name: string;
    version: string;
}

interface PackageJson {
    version: string;
}

function fixupZipName(name: string): string {
    return name.toLowerCase().replaceAll(' ', '_');
}

async function readJSON<T>(file: string): Promise<T> {
    return JSON.parse(await fs.readFile(file, 'utf8')) as T;
}

async function main(): Promise<void> {
    await fs.rm('dist', { recursive: true, force: true });
    await fs.mkdir('dist');

    const zip = new JSZip();

    const addFile = async (file: string, root: JSZip = zip): Promise<void> => {
        const data = await fs.readFile(file);
        root.file(path.basename(file), data);
    };

    const addDir = async (dirpath: string, root: JSZip = zip): Promise<void> => {
        for (const file of await fs.readdir(dirpath, { withFileTypes: true })) {
            if (file.isDirectory()) {
                const dirRoot = root.folder(file.name);
                if (dirRoot) {
                    await addDir(`${dirpath}/${file.name}`, dirRoot);
                }
                continue;
            }
            await addFile(`${dirpath}/${file.name}`, root);
        }
    };

    // The extension's scripts, at the top where the manifest and scripting calls expect them
    const built = await esbuild.build({
        entryPoints: ENTRY_POINTS,
        bundle: true,
        format: 'iife',
        target: 'firefox142',
        outdir: 'out',
        write: false,
    });
    for (const out of built.outputFiles) {
        zip.file(path.basename(out.path), out.contents);
    }

    const icons = zip.folder('icons');
    if (!icons) {
        throw new Error('Could not add icons/ to the zip');
    }
    await addDir('icons', icons);

    // The sources, so the scripts can be rebuilt from them
    const src = zip.folder('src');
    if (!src) {
        throw new Error('Could not add src/ to the zip');
    }
    await addDir('src', src);
    await addFile('build.ts');
    await addFile('tsconfig.json');
    await addFile('tsconfig.build.json');
    await addFile('package-lock.json');
    await addFile('package.json');

    const packageJson = await readJSON<PackageJson>('package.json');
    const manifestJson = await readJSON<Manifest>('manifest.json');
    manifestJson.version = packageJson.version;
    zip.file('manifest.json', JSON.stringify(manifestJson));

    const outFile = createWriteStream(`dist/${fixupZipName(manifestJson.name)}-${manifestJson.version}.zip`);
    await new Promise<void>((resolve, reject) => {
        zip.generateNodeStream()
            .pipe(outFile)
            .on('finish', () => resolve())
            .on('error', reject);
    });
}

main()
    .then(() => {
        console.info('main() done');
    })
    .catch((e: unknown) => {
        console.error('main() error', e);
        process.exitCode = 1;
    });
