import { createWriteStream } from 'node:fs';
import { readdir, stat } from 'node:fs/promises';
import { IncomingMessage } from 'node:http';
import { Agent, request } from 'node:https';
import path from 'node:path';
import { EventEmitter } from 'node:stream';
import { API, Types } from '@opensearch-project/opensearch';
import { ArgumentParser } from 'argparse';
import { DOWNLOAD_PATH } from '../lib/config.js';
import { logger } from '../lib/log.js';
import { client } from '../lib/osclient.js';
import { FileDeletedKeys, FileDownloadedKeys, FileSizeKeys, FileURLKeys, OSItem, OSPost } from '../lib/types.js';
import { getNumericValue, mkdirpFor, pathFixer } from '../lib/utils.js';
import { GIT_REVISION } from '../lib/version.js';

const argumentParse = new ArgumentParser({
  description: 'e621 downloadfiles',
});
argumentParse.add_argument('-t', '--type');
argumentParse.add_argument('-l', '--looper', { action: 'store_true' });
const ARGS = argumentParse.parse_args<{ type: 'file' | 'preview' | 'sample'; looper: boolean }>();

interface QueueEntry {
  url?: string;
  size: number;
  id: string;
  downloaded: boolean;
  deleted: boolean;
  dest: string;
}

type OSBulkType = Types.Core_Bulk.OperationContainer | Types.Core_Bulk.UpdateAction;

const queue: QueueEntry[] = [];
let osQueue: OSBulkType[] = [];
let doneCount = 0;
let errorCount = 0;
let foundCount = 0;
let listCount = 0;
let skippedCount = 0;
let successCount = 0;
let totalCount = 0;

const agent = new Agent({ keepAlive: true });

const DOWNLOAD_KIND = ARGS.type;
const PER_RUN_LIMIT = Number(process.env.DOWNLOADFILES_PER_RUN_LIMIT ?? '10000');
const MAX_PARALLEL = Number(process.env.MAX_PARALLEL ?? '5');
const OS_BATCH_SIZE = Number(process.env.OS_BATCH_SIZE ?? '1000');

// eslint-disable-next-line @typescript-eslint/no-unnecessary-type-conversion
const IS_EXIT_ERROR_IF_FOUND = !!ARGS.looper;

const DOWNLOADED_KEY: FileDownloadedKeys = `${DOWNLOAD_KIND}_downloaded`;
const DELETED_KEY: FileDeletedKeys = `${DOWNLOAD_KIND}_deleted`;
const URL_KEY: FileURLKeys = `${DOWNLOAD_KIND}_url`;
const SIZE_KEY: FileSizeKeys = `${DOWNLOAD_KIND}_size`;

let inProgress = 0;
let isOsDone = false;

const mustNot = [{ term: { [DELETED_KEY]: true } }, { term: { [DOWNLOADED_KEY]: true } }];

const RES_SKIP = 'skipped';

const gotFiles = new Set<string>();
const listedFiles = new Map<string, Set<string>>();

function setHadErrors() {
  process.exitCode = 1;
}

function printStats() {
  logger.info(
    'Total: %i Run: %i Queue: %i Done: %i Success: %i Failed: %i Skipped: %i DirList: %i Percent: %i',
    totalCount,
    Math.min(totalCount, PER_RUN_LIMIT),
    queue.length,
    doneCount,
    successCount,
    errorCount,
    skippedCount,
    listCount,
    Math.floor((doneCount / Math.min(totalCount, PER_RUN_LIMIT)) * 100),
  );
}
printStats();
let scanInterval: NodeJS.Timeout | undefined = setInterval(printStats, 10_000);

const OS_BATCH_SIZE_2 = OS_BATCH_SIZE * 2;
async function osRunBatchUpdate(min: number) {
  if (osQueue.length < min) {
    return;
  }
  const todo = osQueue;
  osQueue = [];

  try {
    await client.bulk({
      body: todo,
    });
    logger.info('Processed %i batched updates', todo.length / 2);
  } catch (error) {
    logger.error('Batch error %s', error);
    setHadErrors();
  }
}

let batcherInterval: NodeJS.Timeout | undefined = setInterval(() => {
  void osRunBatchUpdate(OS_BATCH_SIZE_2);
}, 1000);

async function checkEnd() {
  if (!isOsDone || queue.length > 0 || inProgress > 0) {
    return;
  }

  if (scanInterval) {
    clearInterval(scanInterval);
    scanInterval = undefined;
  }

  if (batcherInterval) {
    clearInterval(batcherInterval);
    batcherInterval = undefined;
  }

  await osRunBatchUpdate(1);
}

async function addURL(item: OSItem) {
  const url = item._source[URL_KEY];

  const file: QueueEntry = {
    url,
    size: item._source[SIZE_KEY] ?? 0,
    id: item._id,
    downloaded: item._source[DOWNLOADED_KEY],
    deleted: item._source[DELETED_KEY],
    dest: url ? path.join(DOWNLOAD_PATH, pathFixer(url.replace(/^https?:\/\//, ''))) : '',
  };

  if (!file.dest || gotFiles.has(file.dest)) {
    inProgress++;
    await downloadDone(file, RES_SKIP);
    return;
  }
  gotFiles.add(file.dest);

  const dir = mkdirpFor(file.dest);

  let fileSet = listedFiles.get(dir);
  if (!fileSet) {
    fileSet = new Set<string>();
    const rdirRes = await readdir(dir);
    for (const dirFile of rdirRes) {
      fileSet.add(dirFile);
    }
    listCount++;
    listedFiles.set(dir, fileSet);
  }

  if (fileSet.has(path.basename(file.dest))) {
    try {
      const stat_res = await stat(file.dest);
      if (stat_res.size === file.size || file.size <= 0) {
        inProgress++;
        await downloadDone(file, RES_SKIP);
        return;
      }
    } catch (error) {
      // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
      if ((error as { code: string }).code !== 'ENOENT') {
        logger.error('addURL error: %s', error);
        return;
      }
    }
  }

  queue.push(file);
  setImmediate(() => {
    void downloadNext();
  });
}

async function downloadDone(file: QueueEntry, success: boolean | 'skipped', fileDeleted = false) {
  if (success === RES_SKIP) {
    skippedCount++;
  } else if (success) {
    successCount++;
  } else {
    errorCount++;
  }
  doneCount++;
  inProgress--;

  setImmediate(() => {
    void downloadNext();
  });

  const documentBody: Partial<OSPost> = {};
  if (success) {
    if (file.downloaded) {
      return;
    }
    documentBody[DOWNLOADED_KEY] = true;
  } else if (fileDeleted) {
    if (file.deleted) {
      return;
    }
    documentBody[DELETED_KEY] = true;
  } else {
    return;
  }

  osQueue.push(
    {
      update: {
        _index: 'e621dumper_posts',
        _id: file.id,
      },
    },
    {
      doc: documentBody,
    },
  );

  await checkEnd();
}

async function requestPromise(url: string): Promise<IncomingMessage> {
  return new Promise((resolve, reject) => {
    request(url, { agent }, resolve).on('error', reject).end();
  });
}

async function waitOnEvent(object: EventEmitter, event: string): Promise<void> {
  return new Promise((resolve) => {
    object.once(event, resolve);
  });
}

async function downloadNext() {
  if (inProgress >= MAX_PARALLEL) {
    return;
  }

  const file = queue.pop();
  if (!file) {
    return;
  }
  inProgress++;

  const out = createWriteStream(file.dest);

  try {
    if (!file.url) {
      throw new Error('No URL');
    }
    const res = await requestPromise(file.url);

    if (res.statusCode === 404) {
      await downloadDone(file, false, true);
      return;
    }

    if (res.statusCode !== 200) {
      logger.error('Bad status code %d on %s', res.statusCode, file.url);
      setHadErrors();
      await downloadDone(file, false);
      return;
    }

    res.pipe(out);

    await waitOnEvent(out, 'finish');

    if (file.size <= 0) {
      await downloadDone(file, true);
      return;
    }

    let isSuccess = false;
    try {
      const stat_res = await stat(file.dest);
      isSuccess = stat_res.size === file.size;
    } catch {
      isSuccess = false;
    }
    if (!isSuccess) {
      setHadErrors();
    }
    await downloadDone(file, isSuccess);
  } catch (error) {
    logger.error('Error %s on %s', error, file.url);
    setHadErrors();
    await downloadDone(file, false);
  }
}

async function getMoreUntilDone(response: API.Search_Response): Promise<boolean> {
  totalCount = getNumericValue(response.body.hits.total);

  if (IS_EXIT_ERROR_IF_FOUND && totalCount > 0 && !process.exitCode) {
    process.exitCode = 2;
  }

  // collect all the records
  const promises: Promise<void>[] = [];
  for (const hit of response.body.hits.hits) {
    foundCount++;
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    promises.push(addURL(hit as unknown as OSItem));
  }
  await Promise.all(promises);

  if (totalCount === foundCount || foundCount >= PER_RUN_LIMIT) {
    logger.info('Queued all OS entries: %i (total %i, cap %i)', foundCount, totalCount, PER_RUN_LIMIT);
    isOsDone = true;
    await checkEnd();
    return false;
  }

  return true;
}

async function main() {
  logger.info(`e621dumper (${GIT_REVISION}) - downloadfiles`);

  let response = await client.search({
    index: 'e621dumper_posts',
    scroll: '60s',
    size: OS_BATCH_SIZE,
    body: {
      query: {
        bool: {
          must_not: mustNot,
          must: { exists: { field: URL_KEY } },
        },
      },
    },
  });

  // eslint-disable-next-line no-await-in-loop
  while (await getMoreUntilDone(response)) {
    // eslint-disable-next-line no-await-in-loop
    response = await client.scroll({
      scroll_id: response.body._scroll_id,
      scroll: '60s',
    });
  }
}

main()
  // eslint-disable-next-line unicorn/prefer-await
  .catch((error) => {
    logger.error('ES scan error, setting early exit: %s', error);
    isOsDone = true;
    setHadErrors();
  })
  // eslint-disable-next-line unicorn/prefer-await
  .then(checkEnd)
  // eslint-disable-next-line unicorn/prefer-top-level-await, unicorn/prefer-await
  .catch((error) => {
    logger.error('Final check error: %s', error);
    setHadErrors();
  });
