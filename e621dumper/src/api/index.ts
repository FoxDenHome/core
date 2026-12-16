import { URL } from 'node:url';
import { Types } from '@opensearch-project/opensearch';
import express, { static as serveStatic, text } from 'express';
import { DOWNLOAD_PATH } from '../lib/config.js';
import { logger } from '../lib/log.js';
import { client } from '../lib/osclient.js';
import { GIT_REVISION } from '../lib/version.js';

const app = express();

app.use(text({ type: '*/*' }));

const PORT = Number(process.env.PORT ?? '8001');
const HOST = process.env.HOST ?? '127.0.0.1';
const { URL_HOST, URL_PROTOCOL } = process.env; /* eslint-disable @typescript-eslint/no-base-to-string */
const URL_FILES_PATH = process.env.URL_FILES_PATH ?? '/files';

app.use('/files', serveStatic(DOWNLOAD_PATH));

type ESRecordType = Record<string, string>;

function filterURL(container: ESRecordType, field: string, request: express.Request) {
  const urlStr = container[field];
  if (!urlStr) {
    return;
  }

  const url = new URL(urlStr);
  url.pathname = `${URL_FILES_PATH}/${url.host}${url.pathname}`;
  if (URL_HOST) {
    url.host = URL_HOST;
  } else {
    url.hostname = request.hostname;
    url.port = String(PORT);
  }
  url.protocol = URL_PROTOCOL ?? request.protocol;
  container[field] = url.href;
}

function filterESHit(hit: Types.Core_Search.Hit, request: express.Request): ESRecordType {
  // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
  const source = hit._source as ESRecordType;
  filterURL(source, 'file_url', request);
  filterURL(source, 'sample_url', request);
  filterURL(source, 'preview_url', request);
  return source;
}

async function processSearch(query: Record<string, unknown>, request: express.Request) {
  const size = request.query.size ? Number(request.query.size.toString()) : 100;
  if (size < 1 || size > 1000) {
    throw new Error('Invalid size');
  }
  const from = request.query.from ? Number(request.query.from.toString()) : 0;
  if (from < 0) {
    throw new Error('Invalid from');
  }

  if (Object.keys(query).length < 1) {
    query.match_all = {};
  }

  const res = await client.search({
    index: 'e621dumper_posts',
    size,
    from,
    body: {
      query,
    },
  });

  for (const hit of res.body.hits.hits) {
    filterESHit(hit, request);
  }

  return res.body.hits;
}

function addTerms(query: Record<string, unknown>, field: string, terms: string[], typ = 'must') {
  if (terms.length < 1) {
    return;
  }

  query.bool ??= {};

  // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
  const qBool = query.bool as Record<string, unknown[] | undefined>;

  qBool[typ] ??= [];

  const qtyp = qBool[typ];
  for (const term of terms) {
    qtyp.push({ match: { [field]: term } });
  }
}

function addNegatableTerms(query: Record<string, unknown>, field: string, terms: string[] | string) {
  const posTerms: string[] = [];
  const negTerms: string[] = [];

  if (!Array.isArray(terms)) {
    terms = [terms];
  }

  for (const term of terms) {
    if (term.startsWith('-')) {
      negTerms.push(term.slice(1));
    } else {
      posTerms.push(term);
    }
  }

  addTerms(query, field, posTerms);
  addTerms(query, field, negTerms, 'must_not');
}

app.get('/api/v1/posts', async (request: express.Request, res: express.Response) => {
  const query = {};
  if (request.query.id) {
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    addNegatableTerms(query, 'id', request.query.id as string[] | string);
  }
  if (request.query.tags) {
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    addNegatableTerms(query, 'tags', request.query.tags as string[] | string);
  }
  try {
    res.send(await processSearch(query, request));
  } catch (error) {
    res.status(400).send(error);
  }
});

app.post('/api/v1/posts', async (request: express.Request, res: express.Response) => {
  try {
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    const query = JSON.parse(request.body as string) as Record<string, unknown>;
    res.send(await processSearch(query, request));
  } catch (error) {
    res.status(400).send(error);
  }
});

app.get('/api/v1/healthcheck', (_: express.Request, res: express.Response) => {
  res.send({ ok: true });
});

app.listen(PORT, HOST, () => {
  logger.info(`e621dumper (${GIT_REVISION}) - API online`);
});

process.on('SIGTERM', () => {
  process.exit(0);
});

process.on('SIGINT', () => {
  process.exit(0);
});
