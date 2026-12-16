import { mkdirSync } from 'node:fs';
import path from 'node:path';

const madeDirectories = new Set();

export function mkdirpFor(file: string): string {
  const dir = path.dirname(file);
  mkdirp(dir);
  return dir;
}

function mkdirp(raw_dir: string): void {
  if (madeDirectories.has(raw_dir)) {
    return;
  }
  const dir = path.normalize(raw_dir);
  if (madeDirectories.has(dir)) {
    return;
  }

  try {
    mkdirSync(dir);
  } catch (error) {
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    switch ((error as { code: string }).code) {
      case 'ENOENT':
        mkdirp(path.dirname(dir));
        mkdirSync(dir);
        break;
      case 'EEXIST':
        break;
      default:
        throw error;
    }
  }

  madeDirectories.add(raw_dir);
  madeDirectories.add(dir);
}

export function getNumericValue(value: unknown): number {
  if (value === null || value === undefined) {
    throw new Error('Value is null or undefined');
  }
  if (typeof value === 'number') {
    return value;
  }
  if (typeof value === 'object') {
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    const numberContainer = (value as { value: number }).value;
    if (typeof numberContainer === 'number') {
      return numberContainer;
    }
  }
  throw new Error('Value is not a number or does not contain a numeric value');
}

export function pathFixer(path_raw: string): string {
  path_raw = path.normalize(path_raw);
  if (path_raw.startsWith('.') || path_raw.startsWith('/')) {
    path_raw = `_${path_raw}`;
  }
  return path_raw;
}
