/* eslint-disable @typescript-eslint/no-base-to-string */
import path from 'node:path';
import { URL } from 'node:url';
import { Types } from '@opensearch-project/opensearch';
import express, { static as serveStatic, text } from 'express';
import { client } from '../db/client.js';
import { DOWNLOAD_PATH } from '../fa/Downloadable.js';
import { logger } from '../lib/log.js';
import { makeHashPath } from '../lib/utils.js';
import { GIT_REVISION } from '../lib/version.js';

const app = express();

app.use('/files', serveStatic(path.join(DOWNLOAD_PATH, 'hashes')));

// The scripts of the search page are built into dist/ui, its static files are served from the source
app.use('/ui', serveStatic(path.join(import.meta.dirname, '..', 'ui')));
app.use('/ui', serveStatic(path.join(import.meta.dirname, '..', '..', 'ui')));

app.use(text({ type: '*/*' }));

const PORT = Number(process.env.PORT ?? '8001');
const HOST = process.env.HOST ?? '127.0.0.1';
const { URL_HOST, URL_PROTOCOL } = process.env;
const URL_FILES_PATH = process.env.URL_FILES_PATH ?? '/files';

type ESRecordType = Record<string, string>;

function filterURL(container: ESRecordType, field: string, hashField: string, outField: string, req: express.Request) {
  const urlStr = container[field];
  const hashPathStr = container[hashField];
  if (!(hashPathStr && urlStr)) {
    return;
  }

  const url = new URL(urlStr);
  const hashPath = makeHashPath(hashPathStr, path.extname(url.pathname));
  url.pathname = `${URL_FILES_PATH}/${hashPath}`;
  if (URL_HOST) {
    url.host = URL_HOST;
  } else {
    url.hostname = req.hostname;
    url.port = String(PORT);
  }
  url.protocol = URL_PROTOCOL ?? req.protocol;
  container[outField] = url.href;
}

function filterESHit(hit: Types.Core_Search.Hit<ESRecordType>, req: express.Request) {
  const source = hit._source;
  if (!source) {
    throw new Error('No source');
  }
  filterURL(source, 'file', 'hash', 'fileLocal', req);
}

async function processSearch(query: Record<string, unknown>, req: express.Request) {
  const size = req.query.size ? Number(req.query.size.toString()) : 100;
  if (size < 1 || size > 1000) {
    throw new Error('Invalid size');
  }
  const from = req.query.from ? Number(req.query.from.toString()) : 0;
  if (from < 0) {
    throw new Error('Invalid from');
  }

  if (Object.keys(query).length < 1) {
    query.match_all = {};
  }

  const res = await client.search({
    index: 'fadumper_submissions',
    size,
    from,
    body: {
      query,
    },
  });

  for (const hit of res.body.hits.hits) {
    filterESHit(hit, req);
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
    qtyp.push({ term: { [field]: term } });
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

app.get('/api/v1/submissions', async (req: express.Request, res: express.Response) => {
  const query = {};
  if (req.query.id) {
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    addNegatableTerms(query, 'id', req.query.id as string[] | string);
  }
  if (req.query.tags) {
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    addNegatableTerms(query, 'tags', req.query.tags as string[] | string);
  }
  if (req.query.descriptionRefersToUsers) {
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    addNegatableTerms(query, 'descriptionRefersToUsers', req.query.descriptionRefersToUsers as string[] | string);
  }
  if (req.query.description) {
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    addNegatableTerms(query, 'description', req.query.description as string[] | string);
  }
  try {
    res.send(await processSearch(query, req));
  } catch (error) {
    res.status(400).send(error);
  }
});

app.post('/api/v1/submissions', async (req: express.Request, res: express.Response) => {
  try {
    // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
    const query = JSON.parse(req.body as string) as Record<string, unknown>;
    res.send(await processSearch(query, req));
  } catch (error) {
    res.status(400).send(error);
  }
});

app.get('/api/v1/healthcheck', (_: express.Request, res: express.Response) => {
  res.send({ ok: true });
});

app.listen(PORT, HOST, () => {
  logger.info(`fadumper (${GIT_REVISION}) - API online`);
});

process.on('SIGTERM', () => {
  process.exit(0);
});

process.on('SIGINT', () => {
  process.exit(0);
});
