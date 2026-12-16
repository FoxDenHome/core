import { readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { SingleInstance } from '@doridian/single-instance';
import { Types } from '@opensearch-project/opensearch';
import { ArgumentParser } from 'argparse';
import { configDotenv } from 'dotenv';
import { client } from '../db/client.js';
import { IDBJournal, IDBSubmission } from '../db/models.js';
import { Client as FAClient } from '../fa/Client.js';
import { DOWNLOAD_PATH } from '../fa/Downloadable.js';
import { HttpError, RawAPI } from '../fa/RawAPI.js';
import { IUserPreview } from '../fa/models.js';
import { logger } from '../lib/log.js';
import { getNumericValue } from '../lib/utils.js';
import { GIT_REVISION } from '../lib/version.js';

configDotenv();

const argParse = new ArgumentParser({
  description: 'FA fetchnew',
});
argParse.add_argument('-t', '--type', { default: 'submission' });
argParse.add_argument('-l', '--looper', { action: 'store_true' });
const ARGS = argParse.parse_args<{ type: 'journal' | 'submission' | 'user' }>();

const FETCH_ONE_OVERRIDE = process.env.FETCHNEW_FETCH_ONE_OVERRIDE ?? '';

const POST_AGE_MIN_MS = Number(process.env.FETCHNEW_POST_AGE_MIN_SECONDS ?? '86400') * 1000;

const lockMutex = new SingleInstance(`fadumper_fetchnew_${ARGS.type}`);

const faRawAPI = new RawAPI(process.env.FA_COOKIE_A, process.env.FA_COOKIE_B);
const faClient = new FAClient(faRawAPI);

type FetchNewWithIDType = 'journal' | 'submission';

async function getMaxID(faType: FetchNewWithIDType) {
  let maxId = -1;
  try {
    maxId = Number((await readFile(path.join(DOWNLOAD_PATH, `${faType}s.max-id`))).toString('utf8').trim());
  } catch (error) {
    logger.error('Error loading maxId file:', error);
  }

  if (maxId <= 0) {
    const maxIdRes = await client.search({
      index: `fadumper_${faType}s`,
      body: {
        aggregations: {
          max_id: {
            // opensearch-js 3.9.0 dropped `field`/`script` from MetricAggregationBase typings
            // TODO: remove once opensearch-js#1154 is fixed (https://github.com/opensearch-project/opensearch-js/issues/1154)
            // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
            max: {
              field: 'id',
            } as Types.Common_Aggregations.MaxAggregation,
          },
        },
      },
    });
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    maxId = getNumericValue(maxIdRes.body.aggregations?.max_id as number | undefined);
  }

  if (maxId < 0) {
    maxId = 0;
  }

  logger.info('Starting with %s (end = %i)', faType, maxId);
  return maxId;
}

async function setMaxID(faType: FetchNewWithIDType, maxId: number) {
  await writeFile(path.join(DOWNLOAD_PATH, `${faType}s.max-id`), String(maxId));
}

async function loopType(faType: FetchNewWithIDType) {
  let maxId = await getMaxID(faType);
  const knownLastId = faType === 'submission' && !FETCH_ONE_OVERRIDE ? await faClient.getMaxSubmissionID() : -1;
  // eslint-disable-next-line no-unmodified-loop-condition
  for (let idToFetch = maxId + 1; knownLastId < 0 || idToFetch <= knownLastId; idToFetch++) {
    if (FETCH_ONE_OVERRIDE) {
      logger.warn('FETCH_ONE_OVERRIDE is set!');
      idToFetch = Number(FETCH_ONE_OVERRIDE);
    }

    logger.info('Next %s ID %i (end = %i; reg = %i)', faType, idToFetch, knownLastId, RawAPI.getRegisteredUserCount());

    let doc: { id: number; createdAt: Date };
    try {
      switch (faType) {
        case 'journal': {
          // eslint-disable-next-line no-await-in-loop
          const journal = await faClient.getJournal(idToFetch);
          const dbJournal: Omit<IDBJournal, 'deleted' | 'downloaded' | 'hash'> = {
            ...journal,
            createdBy: journal.createdBy.id,
            createdByUsername: journal.createdBy.name,
            description: journal.description.text,
            descriptionRefersToJournals: [...journal.description.refersToJournals],
            descriptionRefersToSubmissions: [...journal.description.refersToSubmissions],
            descriptionRefersToUsers: [...journal.description.refersToUsers],
            refreshedAt: new Date(),
            refreshedBy: GIT_REVISION,
          };
          doc = dbJournal;
          // eslint-disable-next-line unicorn/no-break-in-nested-loop
          break;
        }
        case 'submission': {
          // eslint-disable-next-line no-await-in-loop
          const submission = await faClient.getSubmission(idToFetch);
          const dbSubmission: Omit<IDBSubmission, 'deleted' | 'downloaded' | 'hash'> = {
            ...submission,
            file: submission.file.href,
            thumbnail: submission.thumbnail?.href ?? '',
            tags: [...submission.tags],
            createdBy: submission.createdBy.id,
            createdByUsername: submission.createdBy.name,
            description: submission.description.text,
            descriptionRefersToJournals: [...submission.description.refersToJournals],
            descriptionRefersToSubmissions: [...submission.description.refersToSubmissions],
            descriptionRefersToUsers: [...submission.description.refersToUsers],
            refreshedAt: new Date(),
            refreshedBy: GIT_REVISION,
          };
          doc = dbSubmission;
          // eslint-disable-next-line unicorn/no-break-in-nested-loop
          break;
        }
        default:
          throw new Error('Unknown type');
      }
    } catch (error) {
      if (error instanceof HttpError && error.status === 404) {
        logger.info('404 on %s %i', faType, idToFetch);
        if (knownLastId < 0) {
          logger.warn('Fetched 404 without known max ID, exiting');
          break;
        }
        continue;
      }
      logger.error('Error fetching %s %i', faType, idToFetch);
      throw error;
    }

    const postAgeMS = Date.now() - doc.createdAt.getTime();
    if (postAgeMS < POST_AGE_MIN_MS) {
      logger.info(
        'Stop fetching of %s %i because too new (is=%i; min=%i)',
        faType,
        idToFetch,
        postAgeMS,
        POST_AGE_MIN_MS,
      );
      break;
    }

    logger.info('Successfully fetched %s %i', faType, idToFetch);

    // eslint-disable-next-line no-await-in-loop
    await client.update({
      id: doc.id.toString(10),
      index: `fadumper_${faType}s`,
      retry_on_conflict: 3,
      body: {
        doc,
        doc_as_upsert: true,
      },
    });

    if (FETCH_ONE_OVERRIDE) {
      logger.warn('Fetched one, exiting');
      break;
    }

    if (!(idToFetch > maxId)) {
      continue;
    }

    // eslint-disable-next-line no-await-in-loop
    await setMaxID(faType, idToFetch);
    maxId = idToFetch;
  }
}

interface IUserGraphQueueEntry {
  id: string;
  raw: IUserPreview;
  depth: number;
}

interface IGraphOptions {
  scanIncomingWatches: boolean;
  scanOutgoingWatches: boolean;
}

async function buildUserGraph(startUser: string, maxDepth: number, opt: IGraphOptions): Promise<Set<string>> {
  const queue: IUserGraphQueueEntry[] = [];
  const visited = new Set<string>();

  let i = 0;
  for await (const user of faClient.getWatching(startUser)) {
    queue.push({ id: user.id, depth: 1, raw: user });
    i++;
  }
  logger.info('Start user %s is watching %i users', startUser, i);

  while (queue.length > 0) {
    // eslint-disable-next-line unicorn/no-array-front-mutation
    const entry = queue.shift();
    if (entry === undefined) {
      throw new Error('Queue is empty');
    }

    if (visited.has(entry.id)) {
      continue;
    }

    visited.add(entry.id);

    if (entry.depth >= maxDepth) {
      continue;
    }

    logger.info('Checking user %s at depth %i', entry.id, entry.depth);
    if (opt.scanOutgoingWatches) {
      i = 0;
      // eslint-disable-next-line no-await-in-loop
      for await (const user of faClient.getWatching(entry.id)) {
        queue.push({ id: user.id, raw: user, depth: entry.depth + 1 });
        i++;
      }
      logger.info('User %s is watching %i users', entry.id, i);
    }
    if (!opt.scanIncomingWatches) {
      continue;
    }

    i = 0;
    // eslint-disable-next-line no-await-in-loop
    for await (const user of faClient.getWatchedBy(entry.id)) {
      queue.push({ id: user.id, raw: user, depth: entry.depth + 1 });
      i++;
    }
    logger.info('User %s is watched by %i users', entry.id, i);
  }

  return visited;
}

async function safeMain() {
  logger.info(`fadumper (${GIT_REVISION}) - fetchnew`);

  await lockMutex.lock();

  try {
    if (ARGS.type === 'user') {
      if (!process.env.FA_START_USER) {
        throw new Error('Missing or empty FA_START_USER');
      }
      await buildUserGraph(process.env.FA_START_USER, 10, {
        scanIncomingWatches: true,
        scanOutgoingWatches: true,
      });
    } else {
      await loopType(ARGS.type);
    }
  } catch (error) {
    logger.error('Error: %s', error);
    await lockMutex.unlock();
    process.exit(1);
  }

  await lockMutex.unlock();
}

await safeMain();
