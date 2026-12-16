import { Hash } from 'node:crypto';
import { createWriteStream } from 'node:fs';
import { Agent as HttpAgent } from 'node:http';
import { Agent as HttpsAgent } from 'node:https';
import { Stream } from 'node:stream';
import axios, { AxiosError, AxiosResponse, ResponseType } from 'axios';
import { CheerioAPI, load as cheerioLoad } from 'cheerio';
import pLimit from 'p-limit';
import { logger } from '../lib/log.js';
import { delay } from '../lib/utils.js';

export const HTTP_RETRIES = Number(process.env.HTTP_RETRIES ?? '10');
const HTTP_FETCH_TIMEOUT = Number(process.env.HTTP_FETCH_TIMEOUT ?? '10000');
const HTTP_STREAM_TIMEOUT = Number(process.env.HTTP_STREAM_TIMEOUT ?? '30000');

const MIN_DELAY_BETWEEN_REQUESTS_MS = 500;
const RATE_LIMIT_DELAY_BETWEEN_REQUESTS_MS = 60_000;
const limiter = pLimit(1);

const ERROR_UNKNOWN = new Error('Unknown error, this should not happen');

const HTTP_AGENT = new HttpAgent({ keepAlive: true });
const HTTPS_AGENT = new HttpsAgent({ keepAlive: true });

const REGISTERED_USER_REGEX = /(\d+) registered/;
const MAX_BOT_USERS = 15_000;
const USER_LIMIT_DELAY_MS = 15 * 60 * 1000;

export class HttpError extends Error {
  public constructor(
    public readonly status: number,
    public readonly url: URL,
    options?: ErrorOptions,
  ) {
    super(`HTTP error ${status} fetching ${url.href}`, options);
    this.name = 'HttpError';
  }
}

class FASystemError extends Error {
  public constructor(
    private readonly faMessage: string,
    private readonly rawHTML: string,
    options?: ErrorOptions,
  ) {
    super(`System error: ${faMessage}`, options);
    this.name = 'FASystemError';
  }

  public getFAMessage(): string {
    return this.faMessage;
  }

  public getRawHTML(): string {
    return this.rawHTML;
  }
}

export class RawAPI {
  public static readonly BASE_URL = 'https://www.furaffinity.net';
  private static readonly USER_CHECK_URL = new URL('/changelog', RawAPI.BASE_URL);
  private static registeredUserCount = 0;
  private static registeredUserCountLastUpdate = 0;
  private nextRequestTime = 0;

  public constructor(
    private readonly cookieA = '',
    private readonly cookieB = '',
  ) {
    this._fetchRaw = this._fetchRaw.bind(this);
  }

  public static getRegisteredUserCount(): number {
    return this.registeredUserCount;
  }

  public static isRegisteredUserCountBelowLimit(): boolean {
    return this.registeredUserCount <= MAX_BOT_USERS;
  }

  private static checkSystemError($: CheerioAPI): void {
    const titleLower = $('body > section h2').text().trim().toLowerCase();
    if (titleLower !== 'system error') {
      return;
    }

    const errorBody = $('div.section-body');
    throw new FASystemError(errorBody.text().trim(), errorBody.html() ?? '');
  }

  private static checkSystemMessage($: CheerioAPI): void {
    const rootElem = $('section.notice-message');
    if (rootElem.length === 0) {
      return;
    }
    const titleLower = rootElem.find('h2').text().trim().toLowerCase();
    if (titleLower !== 'system message') {
      return;
    }
    let errorBody = rootElem.find('p');
    let text = errorBody.text().trim();
    if (!text) {
      errorBody = rootElem.find('.redirect-message');
      text = errorBody.text().trim();
    }
    throw new FASystemError(text, rootElem.html() ?? '');
  }

  private static checkPageAndUpdateRegUserCount($: CheerioAPI): void {
    const onlineStats = $('div.online-stats');
    if (onlineStats.length === 0) {
      throw new Error('Invalid page (no div.online-stats). Partial load?');
    }

    const regUserCountMatch = REGISTERED_USER_REGEX.exec(onlineStats.text());
    if (!regUserCountMatch?.[1]) {
      throw new Error('Could not find registered user count in online stats');
    }
    this.registeredUserCount = Number(regUserCountMatch[1]);
    this.registeredUserCountLastUpdate = Date.now();
    if (!this.isRegisteredUserCountBelowLimit()) {
      logger.warn(
        'Registered user count is %d, which is above the bot limit of %d. Next check in %s ms.',
        this.registeredUserCount,
        MAX_BOT_USERS,
        USER_LIMIT_DELAY_MS,
      );
    }
  }

  public async downloadFile(url: URL, dest: string, hash?: Hash): Promise<void> {
    const response = await this.fetchRaw(url, 'stream', false);

    const file = createWriteStream(dest);

    await new Promise<void>((resolve, reject) => {
      // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
      const resStream = response.data as Stream;
      resStream.on('data', (chunk: Buffer) => {
        if (hash) {
          hash.update(chunk);
        }
        file.write(chunk, (err) => {
          if (err) {
            reject(err);
          }
        });
      });
      resStream.on('end', () => {
        file.close((err) => {
          if (err) {
            reject(err);
            return;
          }
          resolve();
        });
      });
      resStream.on('error', reject);
    });
  }

  public async fetchHTML(url: URL, retries: number = HTTP_RETRIES, passthruErrors = false): Promise<CheerioAPI> {
    let lastError: unknown = ERROR_UNKNOWN;
    for (let tryNum = 0; tryNum < retries; tryNum++) {
      if (tryNum > 0) {
        // eslint-disable-next-line no-await-in-loop
        await delay(1000 + 100 * 2 ** (tryNum - 1));
      }

      try {
        // eslint-disable-next-line no-await-in-loop
        const response = await this.fetchRaw(url, 'text', true);

        // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
        const responseText = response.data as string;
        const $ = cheerioLoad(responseText);
        RawAPI.checkSystemError($);
        RawAPI.checkSystemMessage($);
        RawAPI.checkPageAndUpdateRegUserCount($);
        return $;
      } catch (error) {
        lastError = error;
        if (error instanceof HttpError && error.status >= 500 && error.status < 600) {
          logger.warn(
            'HTTP error %d fetching %s, retrying (try %d/%d): %s',
            error.status,
            url.href,
            tryNum + 1,
            HTTP_RETRIES,
            error,
          );
          continue;
        }

        if (passthruErrors) {
          throw error;
        }

        if (error instanceof FASystemError) {
          const msg = error.getFAMessage().toLowerCase();
          if (
            msg.includes('the submission you are trying to find is not in our database') ||
            msg.includes('the page you are trying to reach is currently pending deletion by a request from') ||
            msg.includes('access has been disabled to the account and contents of user') ||
            msg.includes('has voluntarily disabled access to their account and all of its contents')
          ) {
            throw new HttpError(404, url);
          }
        }

        logger.warn('Error fetching %s, retrying (try %d/%d): %s', url.href, tryNum + 1, retries, error);
        continue;
      }
    }

    throw lastError;
  }

  private async fetchRaw(url: URL, responseType: ResponseType, includeCookies: boolean): Promise<AxiosResponse> {
    if (includeCookies && (url.protocol !== 'https:' || url.host !== 'www.furaffinity.net')) {
      throw new Error(`Invalid URL for Cookies: ${url.href});`);
    }

    // eslint-disable-next-line @typescript-eslint/unbound-method
    return limiter(this._fetchRaw, url, responseType, includeCookies);
  }

  private async _fetchRaw(url: URL, responseType: ResponseType, includeCookies: boolean): Promise<AxiosResponse> {
    const refreshLeftMs = RawAPI.registeredUserCountLastUpdate + USER_LIMIT_DELAY_MS - Date.now();
    if (responseType === 'text') {
      if (refreshLeftMs > 0 && !RawAPI.isRegisteredUserCountBelowLimit()) {
        await delay(refreshLeftMs);
      }
    } else {
      let needsReloop = refreshLeftMs < 0 || !RawAPI.isRegisteredUserCountBelowLimit();
      while (needsReloop) {
        // This function bypasses the parallelism limit, but NOT the 15 minute per request on too many users limit!
        // eslint-disable-next-line no-await-in-loop
        const response = await this._fetchRaw(RawAPI.USER_CHECK_URL, 'text', true);
        // eslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
        const responseText = response.data as string;
        const $ = cheerioLoad(responseText);
        RawAPI.checkPageAndUpdateRegUserCount($);
        needsReloop = !RawAPI.isRegisteredUserCountBelowLimit();
      }
    }

    const beginNow = Date.now();
    if (beginNow < this.nextRequestTime) {
      await delay(this.nextRequestTime - beginNow);
    }

    let delayInc = MIN_DELAY_BETWEEN_REQUESTS_MS;

    try {
      const res = await axios.request({
        url: url.href,
        method: 'GET',
        httpAgent: HTTP_AGENT,
        httpsAgent: HTTPS_AGENT,
        timeout: responseType === 'stream' ? HTTP_STREAM_TIMEOUT : HTTP_FETCH_TIMEOUT,
        headers: {
          cookie: includeCookies ? `a=${this.cookieA}; b=${this.cookieB}` : undefined,
          'user-agent': 'fadumper (Doridian)',
        },
        responseType,
      });

      return res;
    } catch (error) {
      if (error instanceof AxiosError && error.response) {
        // Code 413/513 are abused by FA for some images somehow...
        if (error.response.status === 513 || error.response.status === 413) {
          return error.response;
        }
        if (error.response.status === 403 || error.response.status === 429) {
          logger.warn('%d fetching %s, treating as rate limit backoff signal', error.response.status, url.href);
          delayInc = RATE_LIMIT_DELAY_BETWEEN_REQUESTS_MS;
        }
        throw new HttpError(error.response.status, url);
      }
      throw error;
    } finally {
      this.nextRequestTime = Date.now() + delayInc;
    }
  }
}
