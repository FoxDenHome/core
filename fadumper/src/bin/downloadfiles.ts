import { SingleInstance } from '@doridian/single-instance';
import { API } from '@opensearch-project/opensearch';
import { ArgumentParser } from 'argparse';
import { configDotenv } from 'dotenv';
import { client } from '../db/client.js';
import { ESItem, IDBDownloadable, IDBSubmission, IDBUser } from '../db/models.js';
import { DownloadableFile } from '../fa/Downloadable.js';
import { RawAPI } from '../fa/RawAPI.js';
import { logger } from '../lib/log.js';
import { downloadOne, getNumericValue } from '../lib/utils.js';
import { GIT_REVISION } from '../lib/version.js';

configDotenv();

const argParse = new ArgumentParser({
  description: 'FA downloadfiles',
});
argParse.add_argument('-t', '--type', { default: 'submission' });
argParse.add_argument('-l', '--looper', { action: 'store_true' });
argParse.add_argument('--touch', { action: 'store_true' });
const ARGS = argParse.parse_args<{ type: 'submission' | 'user'; looper: boolean; touch: boolean }>();

const PER_RUN_LIMIT = Number(process.env.DOWNLOADFILES_PER_RUN_LIMIT ?? '10000');
const WATCHDOG_TIMEOUT = Number(process.env.DOWNLOADFILES_WATCHDOG_TIMEOUT ?? '180') * 1000;
let watchdogTimer: NodeJS.Timeout | undefined;

const lockMutex = new SingleInstance(`fadumper_downloadfiles_${ARGS.type}`);

function feedWatchdog() {
  if (watchdogTimer) {
    clearTimeout(watchdogTimer);
  }

  watchdogTimer = setTimeout(() => {
    logger.error('Timeout reached, setting early exit');
    osDone = true;
    setHadErrors();
    process.exit(1);
  }, WATCHDOG_TIMEOUT);
}

interface QueueEntry {
  downloads: DownloadableFile[];
  item: ESItem<IDBDownloadable>;
}

const queue: QueueEntry[] = [];
let doneCount = 0;
let errorCount = 0;
let foundCount = 0;
let skippedCount = 0;
let successCount = 0;
let totalCount = 0;

const MAX_PARALLEL = Number(process.env.DOWNLOADFILES_CONCURRENCY ?? '10');
const OS_BATCH_SIZE = 1000;

// eslint-disable-next-line @typescript-eslint/no-unnecessary-type-conversion
const EXIT_ERROR_IF_FOUND = !!ARGS.looper;

let inProgress = 0;
let osDone = false;

const faRawAPI = new RawAPI(process.env.FA_COOKIE_A, process.env.FA_COOKIE_B);

const mustNot = [{ term: { downloaded: true } }, { term: { deleted: true } }];

const RES_SKIP = 'skipped';

function setHadErrors() {
  process.exitCode = 1;
}

function printStats() {
  if (!RawAPI.isRegisteredUserCountBelowLimit()) {
    feedWatchdog();
  }
  logger.info(
    'Total: %i Run: %i Queue: %i Done: %i Success: %i Failed: %i Skipped: %i Percent: %i RegUsers: %i',
    totalCount,
    Math.min(totalCount, PER_RUN_LIMIT),
    queue.length,
    doneCount,
    successCount,
    errorCount,
    skippedCount,
    Math.floor((doneCount / Math.min(totalCount, PER_RUN_LIMIT)) * 100),
    RawAPI.getRegisteredUserCount(),
  );
}
printStats();
let scanInterval: NodeJS.Timeout | undefined = setInterval(printStats, 10_000);

function handleError(error: Error) {
  logger.error('Error %s', error);
  setHadErrors();
}

async function checkEnd() {
  if (!osDone || queue.length > 0 || inProgress > 0) {
    return;
  }

  if (scanInterval) {
    clearInterval(scanInterval);
    scanInterval = undefined;
  }

  printStats();

  try {
    await lockMutex.unlock();
  } catch {
    // ignore
  }

  process.exit(process.exitCode);
}

interface DLURL {
  url: string;
  hash: string | undefined;
}

async function addSubmission(submission: ESItem<IDBSubmission>) {
  if (submission._source.external) {
    await downloadDone(
      {
        item: submission,
        downloads: [],
      },
      RES_SKIP,
    );
    return;
  }

  await addURL(submission, [
    {
      url: submission._source.file,
      hash: submission._source.hash,
    },
  ]);
}

async function addUser(user: ESItem<IDBUser>) {
  if (!user._source.avatar) {
    return;
  }

  await addURL(user, [
    {
      url: user._source.avatar,
      hash: user._source.hash,
    },
  ]);
}

async function addURL(item: ESItem<IDBDownloadable>, urls: DLURL[]) {
  const entry: QueueEntry = {
    item,
    downloads: urls.map((url) => {
      if (!url.url) {
        throw new Error(`No URL: _index=${item._index} _id=${item._id} -> ${JSON.stringify(url)}`);
      }

      return new DownloadableFile(faRawAPI, url.url, url.hash, ARGS.touch);
    }),
  };

  if (entry.downloads.length < 1) {
    throw new Error(`No URLs: _index=${item._index} _id=${item._id}`);
  }

  if ((await Promise.all(entry.downloads.map(async (dl) => dl.isDownloaded()))).every(Boolean)) {
    inProgress++;
    if (ARGS.touch) {
      await Promise.all(entry.downloads.map(async (dl) => dl.touch()));
    }
    await downloadDone(entry, RES_SKIP);
    return;
  }

  queue.push(entry);
  setImmediate(() => {
    // eslint-disable-next-line unicorn/prefer-await
    downloadNext().catch(handleError);
  });
}

async function downloadDone(entry: QueueEntry, success: boolean | 'skipped', fileDeleted = false, fileHash?: string) {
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
    // eslint-disable-next-line unicorn/prefer-await
    downloadNext().catch(handleError);
  });

  const doc: {
    downloaded?: boolean;
    deleted?: boolean;
    hash?: string;
  } = {};
  if (success) {
    doc.downloaded = true;
    if (fileHash) {
      doc.hash = fileHash;
    } else if (success !== RES_SKIP) {
      logger.error('No hash for _index=%s _id=%s', entry.item._index, entry.item._id);
      await checkEnd();
      return;
    }
  } else if (fileDeleted) {
    doc.deleted = true;
  } else {
    await checkEnd();
    return;
  }

  await client.update({
    index: entry.item._index,
    id: entry.item._id,
    retry_on_conflict: 3,
    body: {
      doc,
    },
  });

  await checkEnd();
}

async function downloadNext(): Promise<void> {
  if (inProgress >= MAX_PARALLEL) {
    return;
  }

  const entry = queue.pop();
  if (!entry) {
    return;
  }
  inProgress++;

  try {
    feedWatchdog();
    const results = await Promise.all(entry.downloads.map(downloadOne));
    const [mainFileExists] = results;
    const [mainDownload] = entry.downloads;
    const mainResultHash = mainFileExists ? mainDownload?.getHash() : undefined;
    await downloadDone(entry, mainFileExists ?? RES_SKIP, !mainFileExists, mainResultHash);
  } catch (error) {
    logger.error('Error on _index=%s _id=%s: %s', entry.item._index, entry.item._id, error);
    setHadErrors();
    await downloadDone(entry, false);
  }
  feedWatchdog();
}

async function getMoreUntilDone(response: API.Search_Response): Promise<boolean> {
  totalCount = getNumericValue(response.body.hits.total);

  if (EXIT_ERROR_IF_FOUND && totalCount > 0 && !process.exitCode) {
    process.exitCode = 2;
  }

  // collect all the records
  const promises: Promise<void>[] = [];
  for (const hit of response.body.hits.hits) {
    foundCount++;
    switch (ARGS.type) {
      case 'submission':
        // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
        promises.push(addSubmission(hit as ESItem<IDBSubmission>));
        // eslint-disable-next-line unicorn/no-break-in-nested-loop
        break;
      case 'user':
        // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
        promises.push(addUser(hit as ESItem<IDBUser>));
        // eslint-disable-next-line unicorn/no-break-in-nested-loop
        break;
      default:
        throw new Error('Unknown type');
    }
  }
  await Promise.all(promises);

  if (totalCount === foundCount || foundCount >= PER_RUN_LIMIT) {
    logger.info('Queued all ES entries: %i (total %i, cap %i)', foundCount, totalCount, PER_RUN_LIMIT);
    osDone = true;
    await checkEnd();
    return false;
  }

  return true;
}

async function main() {
  feedWatchdog();

  let response = await client.search({
    index: `fadumper_${ARGS.type}s`,
    scroll: '60s',
    size: OS_BATCH_SIZE,
    body: {
      query: {
        bool: {
          must_not: mustNot,
        },
      },
    },
  });

  // eslint-disable-next-line no-await-in-loop
  while (await getMoreUntilDone(response)) {
    feedWatchdog();
    // eslint-disable-next-line no-await-in-loop
    response = await client.scroll({
      scroll_id: response.body._scroll_id,
      scroll: '60s',
    });
    feedWatchdog();
  }

  feedWatchdog();
}

async function safeMain() {
  logger.info(`fadumper (${GIT_REVISION}) - downloadfiles`);

  await lockMutex.lock();

  feedWatchdog();

  try {
    await main();
  } catch (error) {
    logger.error('ES scan error, setting early exit: %s', error);
    osDone = true;
    setHadErrors();
  }

  feedWatchdog();

  try {
    await checkEnd();
  } catch (error) {
    logger.error('Error on checkEnd: %s', error);
    setHadErrors();
  }
}

await safeMain();
