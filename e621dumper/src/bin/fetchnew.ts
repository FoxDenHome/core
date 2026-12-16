import { readFileSync, writeFileSync } from 'node:fs';
import path from 'node:path';
import type { Types } from '@opensearch-project/opensearch';
import { DOWNLOAD_PATH } from '../lib/config.js';
import { requestPromiseReadBody } from '../lib/http.js';
import { logger } from '../lib/log.js';
import { client } from '../lib/osclient.js';
import { APIPost, APITag, OSPost, tagCategoryMap, TagClass, TagType, tagTypeMap } from '../lib/types.js';
import { getNumericValue } from '../lib/utils.js';
import { GIT_REVISION } from '../lib/version.js';

const MAX_ID_PATH = path.join(DOWNLOAD_PATH, 'e621.maxid');

const API_USER = process.env.API_USER ?? '';
const API_KEY = process.env.API_KEY ?? '';

const POST_AGE_MIN_MS = Number(process.env.FETCHNEW_POST_AGE_MIN_SECONDS ?? '86400') * 1000;

interface PostPage {
  items: OSPost[];
  minId: number;
}

interface ESBulkOperation {
  update: {
    _id: string;
    _index: 'e621dumper_posts';
    retry_on_conflict: number;
  };
}

interface ESPostDocument {
  doc_as_upsert: true;
  doc: OSPost;
}

const API_BASE = 'https://e621.net';
const API_REQUEST_OPTIONS = {
  auth: `${API_USER}:${API_KEY}`,
  headers: { 'User-Agent': 'e621dumper (Doridian)' },
  timeout: 10_000,
};

// e621 allows at most 320 results per page, which also caps how many tags we can look up per request
const TAG_LOOKUP_BATCH_SIZE = 320;
// Keep request URLs well within server limits for long tag names
const TAG_LOOKUP_MAX_QUERY_LENGTH = 6000;
const TAG_LOOKUP_DELAY_MS = 500;

const tagTypeCache = new Map<string, TagType>();

async function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => {
    setTimeout(resolve, ms);
  });
}

async function apiGetArray<T>(urlPath: string): Promise<T[]> {
  const res = await requestPromiseReadBody(`${API_BASE}${urlPath}`, API_REQUEST_OPTIONS);
  const body: unknown = JSON.parse(res);
  if (!Array.isArray(body)) {
    throw new TypeError(`Unexpected API response for ${urlPath}: ${res.slice(0, 500)}`);
  }
  // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
  return body as T[];
}

function chunkTagNames(names: string[]): string[][] {
  const chunks: string[][] = [];
  let current: string[] = [];
  let currentLength = 0;
  for (const name of names) {
    // Account for the encoded comma separator
    const encodedLength = encodeURIComponent(name).length + 3;
    if (
      current.length > 0 &&
      (current.length >= TAG_LOOKUP_BATCH_SIZE || currentLength + encodedLength > TAG_LOOKUP_MAX_QUERY_LENGTH)
    ) {
      chunks.push(current);
      current = [];
      currentLength = 0;
    }
    current.push(name);
    currentLength += encodedLength;
  }
  if (current.length > 0) {
    chunks.push(current);
  }
  return chunks;
}

async function loadTagTypes(names: Iterable<string>): Promise<void> {
  const missing = [...new Set(names)].filter((name) => !tagTypeCache.has(name));
  if (missing.length < 1) {
    return;
  }

  logger.info('Looking up categories for %d tags', missing.length);
  for (const chunk of chunkTagNames(missing)) {
    const query = new URLSearchParams({
      limit: TAG_LOOKUP_BATCH_SIZE.toString(10),
      'search[name]': chunk.join(','),
      'search[hide_empty]': '0',
    });
    // eslint-disable-next-line no-await-in-loop
    const tags = await apiGetArray<APITag>(`/tags.json?${query.toString()}`);
    for (const tag of tags) {
      tagTypeCache.set(tag.name, tagCategoryMap[tag.category] ?? 'unknown');
    }
    // Do not keep asking for tags e621 does not know about
    for (const name of chunk) {
      if (!tagTypeCache.has(name)) {
        tagTypeCache.set(name, 'unknown');
      }
    }
    // eslint-disable-next-line no-await-in-loop
    await sleep(TAG_LOOKUP_DELAY_MS);
  }
}

function fixArray(a?: string[] | string, s = ' ') {
  if (a) {
    if (typeof a === 'string') {
      a = a.split(s);
    }
    return Array.from(new Set(a));
  }
  return [];
}

function fixTags(v: APIPost | OSPost, name: TagClass) {
  const tags = fixArray(v[name]);

  // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
  const vany = v as unknown as Record<string, string[]>;
  vany[name] = tags;
  for (const typ of tagTypeMap) {
    vany[`${name}_${typ}`] = [];
  }

  for (const tag of tags) {
    const field = `${name}_${tagTypeCache.get(tag) ?? 'unknown'}`;
    vany[field] ??= [];
    vany[field].push(tag);
  }
}

// Flatten file info into the flat file, sample and preview fields
function fixFiles(v: APIPost) {
  // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
  const ve = v as unknown as Record<string, unknown>;
  const { meta, original, sample, preview } = v.files;
  ve.file_url = original.url ?? undefined;
  ve.file_size = meta.size ?? undefined;
  ve.file_width = original.width ?? undefined;
  ve.file_height = original.height ?? undefined;
  ve.file_ext = meta.ext ?? undefined;
  ve.md5 = meta.md5 ?? undefined;
  ve.sample_url = sample.jpg ?? undefined;
  ve.sample_width = sample.width ?? undefined;
  ve.sample_height = sample.height ?? undefined;
  ve.preview_url = preview.jpg ?? undefined;
  ve.preview_width = preview.width ?? undefined;
  ve.preview_height = preview.height ?? undefined;
  delete ve.files;
}

function fixStats(v: APIPost) {
  // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
  const ve = v as unknown as Record<string, unknown>;
  ve.score = v.stats.score.total;
  ve.fav_count = v.stats.fav_count;
  ve.comment_count = v.stats.comment_count;
  delete ve.stats;
}

function fixRelationships(v: APIPost) {
  // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
  const ve = v as unknown as Record<string, unknown>;
  ve.parent_id = v.relationships?.parent_id ?? undefined;
  v.children = (v.relationships?.children ?? []).map((id) => id.toString(10));
  ve.has_children = v.has?.children ?? v.children.length > 0;
  ve.has_active_children = v.has?.active_children ?? false;
  ve.has_notes = v.has?.notes ?? false;
  delete ve.relationships;
  delete ve.has;
}

function normalizer(v: APIPost): OSPost {
  // Uniq sources
  const s = v.sources ?? [];
  if (v.source) {
    s.push(v.source);
  }
  delete v.source;
  v.sources = Array.from(new Set(s));

  fixTags(v, 'tags');
  fixTags(v, 'locked_tags');

  fixFiles(v);
  fixStats(v);
  fixRelationships(v);

  // Fix date
  // eslint-disable-next-line unicorn/no-unreadable-new-expression
  v.created_at = new Date(v.created_at).toISOString();

  // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
  return v as unknown as OSPost;
}

async function getPage(beforeId?: number): Promise<PostPage> {
  const posts = await apiGetArray<APIPost>(
    `/posts.json?limit=320${beforeId ? `&tags=${encodeURIComponent(`id:<${beforeId}`)}` : ''}`,
  );
  if (posts.length < 1) {
    return {
      items: [],
      minId: 0,
    };
  }

  await loadTagTypes(posts.flatMap((post) => [...(post.tags ?? []), ...(post.locked_tags ?? [])]));

  const items = posts.map((v: APIPost) => normalizer(v));
  if (items.length < 1 || !items[0]) {
    throw new Error('No items in page');
  }

  let minId = items[0].id;
  for (const item of items) {
    const { id } = item;
    if (id < minId) {
      minId = id;
    }
  }

  return {
    items,
    minId,
  };
}

async function getPageWithRetry(retries: number, beforeId?: number): Promise<PostPage> {
  for (let index = 1; index < retries; index++) {
    try {
      // eslint-disable-next-line no-await-in-loop
      const res = await getPage(beforeId);
      return res;
    } catch (error) {
      logger.error('Error fetching page: %s', error);
    }
  }
  return getPage(beforeId);
}

async function main() {
  logger.info(`e621dumper (${GIT_REVISION}) - fetchnew`);

  let maxId = -1;
  try {
    maxId = Number(readFileSync(MAX_ID_PATH).toString('utf8').trim());
  } catch (error) {
    logger.error('Error loading maxId file: %s', error);
  }

  if (maxId < 0) {
    const maxIdRes = await client.search({
      index: 'e621dumper_posts',
      body: {
        aggregations: {
          max_id: {
            // TODO: Remove assertion once https://github.com/opensearch-project/opensearch-js/issues/1154 is fixed
            // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
            max: {
              field: 'id',
            } as Types.Common_Aggregations.MaxAggregation,
          },
        },
      },
    });
    maxId = getNumericValue(maxIdRes.body.aggregations?.max_id);
  }

  logger.info('Starting with maxId = %d', maxId);

  let _maxId = maxId;

  let beforeId;
  while (true) {
    type ESQueueEntry = ESBulkOperation | ESPostDocument;
    logger.info('Asking with beforeId = %d', beforeId);
    // eslint-disable-next-line no-await-in-loop
    const data: PostPage = await getPageWithRetry(3, beforeId);
    logger.info('Got answer. Inserting into DB...');
    if (data.items.length < 1) {
      logger.info('Exhausted pages!');
      break;
    }

    const pageQueue: ESQueueEntry[] = [];

    let skipCount = 0;

    for (const item of data.items) {
      // eslint-disable-next-line unicorn/no-unreadable-new-expression
      if (Date.now() - new Date(item.created_at).getTime() < POST_AGE_MIN_MS) {
        skipCount++;

        continue;
      }

      // eslint-disable-next-line unicorn/no-unreadable-new-expression
      item.refreshed_at = new Date().toISOString();
      item.refreshed_by = GIT_REVISION;

      pageQueue.push(
        {
          update: {
            _id: item.id.toString(10),
            _index: 'e621dumper_posts',
            retry_on_conflict: 3,
          },
        },
        {
          doc: item,
          doc_as_upsert: true,
        },
      );

      if (item.id > _maxId) {
        _maxId = item.id;
      }
    }

    logger.info('Skipped %d posts due to age', skipCount);

    if (pageQueue.length <= 0) {
      logger.info('Empty batch! Going to next page...');
    } else {
      // eslint-disable-next-line no-await-in-loop
      const result = await client.bulk({
        body: pageQueue,
      });

      if (result.body.errors) {
        throw new Error(JSON.stringify(result));
      }
    }

    if (data.minId <= maxId) {
      logger.info('Done!');
      break;
    }
    beforeId = data.minId;
  }

  writeFileSync(MAX_ID_PATH, String(_maxId));
}

async function safeMain() {
  try {
    await main();
  } catch (error) {
    logger.error('Main error %s', error);
    process.exit(1);
  }
}

void safeMain();
