/* eslint-disable unicorn/no-break-in-nested-loop */
/* eslint-disable max-lines-per-function */
/* eslint-disable complexity */
/* eslint-disable max-depth */
import { Cheerio, CheerioAPI } from 'cheerio';
import { isTag, isText } from 'domhandler';
import { logger } from '../lib/log.js';
import {
  IJournal,
  IPaginatedResponse,
  ISubmission,
  ISubmissionPreview,
  IUser,
  IUserPreview,
  IUserTextContent,
} from './models.js';

// cheerio bundles its own (older) domhandler major, so derive its node types from cheerio itself
// instead of importing them from our direct domhandler dependency (different ElementType enum)
type Element = ReturnType<Cheerio<never>['children']>[number];

const isFurAffinityUrl = (url: URL): boolean => url.host === 'www.furaffinity.net' || url.host === 'furaffinity.net';

// eslint-disable-next-line @typescript-eslint/no-extraneous-class
export class PageParser {
  private static readonly USER_ID_REGEX = /\/user\/([^/]+)(\/|$)/;
  private static readonly SUBMISSION_ID_REGEX = /\/view\/([^/]+)(\/|$)/;
  private static readonly STRIP_TRAILING_SLASHES = /\/+$/;
  private static readonly STRIP_INVISIBLE_WHITESPACE_PRE = /\s+/g;
  private static readonly STRIP_INVISIBLE_WHITESPACE_POST = /([\n ]) +/g;
  private static readonly QUOTE_NAME_SUFFIX = 'wrote:';
  private static readonly FA_URL_WRAPPER = 'https://www.furaffinity.net/externalurl/';

  private static readonly BODYFUL_BBCODE_TAGS = new Set([
    'b',
    'i',
    'u',
    's',
    'sup',
    'sub',
    'center',
    'right',
    'left',
    'h1',
    'h2',
    'h3',
    'h4',
    'h5',
    'h6',
    'spoiler',
  ]);
  private static readonly BODYLESS_BBCODE_TAGS = new Set(['hr']);

  public static enhanceResultWithPagination<Entry>(
    result: Entry,
    $: CheerioAPI,
    reqUrl: URL,
    nextPageMatcher: string,
    prevPageMatcher: string,
  ): IPaginatedResponse<Entry> {
    return {
      nextPage: this.parsePageUrl(reqUrl, $(`form:contains("${nextPageMatcher}")`).attr('action')),
      prevPage: this.parsePageUrl(reqUrl, $(`form:contains("${prevPageMatcher}")`).attr('action')),
      data: result,
    };
  }

  public static parseSubmission($: CheerioAPI, reqUrl: URL): Omit<ISubmission, 'id'> {
    const tags = new Set<string>();

    $('div.submission-tags a').each((_, elem) => {
      const txt = elem.attribs['data-tag-name']?.trim();
      if (!txt) {
        return;
      }
      tags.add(txt);
    });

    let external = false;
    let subSrc = $('a.button:contains("Download")').attr('href');
    if (!subSrc) {
      external = true;
      subSrc = $('a.button:contains("Open")').attr('href');
      if (!subSrc) {
        throw new Error('Unknown submissiont type');
      }
    }
    const thumbSrc = $('img#submissionImg').attr('data-preview-src');

    return {
      external,
      thumbnail: thumbSrc ? new URL(thumbSrc, reqUrl) : undefined,
      file: new URL(subSrc, reqUrl),
      title: $('div.submission-title').text().trim(),
      createdBy: this.parseUserAnchor(reqUrl, $('div.submission-description-artist a').first(), false),
      description: this.parseHTMLUserContent($, $('div.submission-description-text'), reqUrl),
      createdAt: this.parseFADate($('span.popup_date').first().attr('title')?.trim()),
      tags,
      raw: $.html(),
    };
  }

  public static parseJournal($: CheerioAPI, reqUrl: URL): Omit<IJournal, 'id'> {
    return {
      title: $('div.journal-title').text().trim(),
      createdBy: this.parseUserAnchor(reqUrl, $('userpage-nav-avatar a').first(), true, $('h1 username').first()),
      description: this.parseHTMLUserContent($, $('div.journal-content'), reqUrl),
      createdAt: this.parseFADate($('span.popup_date').first().attr('title')?.trim()),
      raw: $.html(),
    };
  }

  public static parsesUserPage($: CheerioAPI, reqUrl: URL): IUser {
    const avatar = $('userpage-nav-avatar img').attr('src');
    const userPreview = this.parseUserAnchor(
      reqUrl,
      $('userpage-nav-avatar a').first(),
      true,
      $('h1 username').first(),
    );

    const userTitle = $('username.user-title').text().trim().split('|');
    const userType = userTitle.length > 1 ? (userTitle[0]?.trim() ?? '') : '';
    const createdAt = this.parseFADate(userTitle.at(-1)?.trim());

    return {
      ...userPreview,
      avatar: avatar ? new URL(avatar, reqUrl) : undefined,
      description: this.parseHTMLUserContent($, $('div.userpage-profile'), reqUrl),
      type: userType,
      createdAt,
      raw: $.html(),
    };
  }

  public static parseUserAnchor(
    reqUrl: URL,
    elem: Cheerio<Element>,
    nameHasPrefix: boolean,
    nameElem: Cheerio<Element> = elem,
    nameOptional = false,
  ): IUserPreview {
    // eslint-disable-next-line unicorn/no-unreadable-new-expression
    const idRaw = this.USER_ID_REGEX.exec(new URL(elem.attr('href') ?? '', reqUrl).pathname.toLowerCase())?.[1];
    if (!idRaw) {
      throw new Error(`Could not parse user anchor: ${elem.toString()}`);
    }

    const id = decodeURIComponent(idRaw);

    let name = nameElem.text();
    if (!name) {
      name = nameElem.find('img').attr('alt') ?? '';
    }
    name = name.trim();
    if (nameHasPrefix) {
      name = name.slice(1);
    }

    if (nameOptional && !name) {
      return {
        id,
        name,
      };
    }

    return {
      id,
      name,
    };
  }

  public static parseSubmissionAnchor(elem: Cheerio<Element>): string | undefined {
    return this.SUBMISSION_ID_REGEX.exec(elem.attr('href') ?? '')?.[1];
  }

  public static parseSubmissionFigure(reqUrl: URL, elem: Cheerio<Element>): ISubmissionPreview {
    const figCaption = elem.find('figcaption');
    return {
      id: Number(this.parseSubmissionAnchor(elem.find('a')) ?? 'x'),
      thumbnail: new URL(elem.find('img').attr('src') ?? '', reqUrl),
      title: figCaption.find('p:first').text().trim(),
      createdBy: this.parseUserAnchor(reqUrl, figCaption.find('p:last a').first(), false),
    };
  }

  public static parseJournalSection($: CheerioAPI, elem: Cheerio<Element>, reqUrl: URL): Omit<IJournal, 'createdBy'> {
    return {
      id: Number(elem.attr('id')?.replace('jid:', '') ?? 'X'),
      title: elem.find('.section-header h2').text().trim(),
      createdAt: this.parseFADate(elem.find('.popup_date').attr('title')?.trim()),
      description: this.parseHTMLUserContent($, elem.find('.journal-body'), reqUrl),
      raw: elem.html() ?? '',
    };
  }

  private static parsePageUrl(reqUrl: URL, pageHref: string | undefined): number | undefined {
    if (!pageHref) {
      return undefined;
    }

    const pageUrl = new URL(pageHref, reqUrl);
    const normalizedPagePath = this.normalizedPath(pageUrl);
    // If the link has the same as the current page, we have to assume we're at the end
    return this.normalizedPath(reqUrl) === normalizedPagePath
      ? undefined
      : Number(normalizedPagePath.split('/').pop() ?? '1');
  }

  private static normalizedPath(url: URL): string {
    return url.pathname.replace(this.STRIP_TRAILING_SLASHES, '');
  }

  private static parseFADate(date: string | undefined): Date {
    if (!date) {
      throw new Error('No date provided');
    }
    // TODO: Timezone?
    return new Date(date);
  }

  private static parseHTMLUserContent($: CheerioAPI, elem: Cheerio<Element>, reqUrl: URL): IUserTextContent {
    const content: IUserTextContent = {
      text: '',
      refersToUsers: new Set(),
      refersToSubmissions: new Set(),
      refersToJournals: new Set(),
    };
    this.parseHTMLUserContentInner($, elem, reqUrl, content);
    return content;
  }

  private static parseHTMLUserContentInner(
    $: CheerioAPI,
    elem: Cheerio<Element>,
    reqUrl: URL,
    content: IUserTextContent,
  ): void {
    const addToResult = (str: string) => {
      const endsWithSpace = str.endsWith(' ');
      content.text +=
        (!content.text.endsWith(' ') && str.startsWith(' ') ? ' ' : '') + str.trim() + (endsWithSpace ? ' ' : '');
    };

    const checkLinkToAdd = (link: URL) => {
      if (!isFurAffinityUrl(link)) {
        return;
      }

      // Links always start with a slash
      const [linkType, linkID] = link.pathname.slice(1).split('/', 2);
      if (!linkType || !linkID) {
        return;
      }

      switch (linkType) {
        case 'user':
        case 'gallery':
        case 'scraps':
        case 'journals':
        case 'favorites':
        case 'commissions':
        case 'stats':
          content.refersToUsers.add(linkID);
          break;
        case 'view':
          content.refersToSubmissions.add(Number(linkID));
          break;
        case 'journal':
          content.refersToJournals.add(Number(linkID));
          break;
        default:
          break;
      }
    };

    const checkLinkToAddSafe = (link: string | undefined) => {
      if (!link) {
        return;
      }

      let url;
      try {
        url = new URL(link, reqUrl);
      } catch {
        return;
      }

      checkLinkToAdd(url);
    };

    const parseUserAnchorSafe = (childCheerio: Cheerio<Element>): IUserPreview => {
      let userPreview;
      try {
        userPreview = this.parseUserAnchor(reqUrl, childCheerio, false, undefined, true);
      } catch {
        return {
          id: '',
          name: childCheerio.text().trim(),
        };
      }

      content.refersToUsers.add(userPreview.id);
      return userPreview;
    };

    for (const child of elem.contents()) {
      // domhandler's guards only compare the node's string `type`, which is identical across majors
      // eslint-disable-next-line @typescript-eslint/no-unsafe-enum-assignment, @typescript-eslint/no-unsafe-class-instance-assignment
      if (isText(child)) {
        addToResult(child.data.replace(this.STRIP_INVISIBLE_WHITESPACE_PRE, ' '));
        continue;
      }

      // eslint-disable-next-line @typescript-eslint/no-unsafe-enum-assignment, @typescript-eslint/no-unsafe-class-instance-assignment
      if (!isTag(child)) {
        continue;
      }

      const childCheerio = $(child);
      let handled = false;

      switch (child.tagName.toLowerCase()) {
        case 'br':
          // Do not call addToResult as this never gets whitespaces
          content.text += '\n';
          handled = true;
          break;
        case 'a':
          if (childCheerio.hasClass('iconusername')) {
            const hasUsernameSuffix = !!childCheerio.text().trim();
            const userPreview = parseUserAnchorSafe(childCheerio);
            addToResult(hasUsernameSuffix ? `:icon${userPreview.name}:` : `:${userPreview.name}icon:`);
            handled = true;
            break;
          }

          if (childCheerio.hasClass('linkusername')) {
            const userPreview = parseUserAnchorSafe(childCheerio);
            addToResult(`:link${userPreview.name}:`);
            handled = true;
            break;
          }

          if (childCheerio.hasClass('named_url') || childCheerio.hasClass('auto_link')) {
            let href = childCheerio.attr('href');
            if (href?.startsWith(this.FA_URL_WRAPPER)) {
              try {
                const parsedHref = new URL(href);
                href = parsedHref.searchParams.get('q') ?? undefined;
              } catch {
                // Ignore if the URL is invalid
              }
            }
            checkLinkToAddSafe(href);
            addToResult(`[url=${href}]`);
            this.parseHTMLUserContentInner($, childCheerio, reqUrl, content);
            addToResult('[/url]');
            handled = true;
            break;
          }

          handled = true;
          logger.warn('Unhandled link: %s', childCheerio.toString());
          break;
        case 'wbr':
          handled = true;
          break;
        case 'strong':
        case 'code':
        case 'span':
        case 'sup':
        case 'sub':
        case 'u':
        case 'b':
        case 's':
        case 'i':
        case 'h1':
        case 'h2':
        case 'h3':
        case 'h4':
        case 'h5':
        case 'h6':
        case 'p':
        case 'div':
          // These footers are silly
          if (childCheerio.hasClass('submission-footer')) {
            handled = true;
            break;
          }

          if (childCheerio.hasClass('bbcode')) {
            const style = childCheerio.css('color');
            if (style) {
              addToResult(`[color=${style}]`);
              this.parseHTMLUserContentInner($, childCheerio, reqUrl, content);
              addToResult('[/color]');
              handled = true;
              break;
            }

            if (childCheerio.hasClass('bbcode_quote')) {
              const nameEle = childCheerio.find('.bbcode_quote_name');
              let authorName = nameEle.text().trim();
              if (authorName.endsWith(this.QUOTE_NAME_SUFFIX)) {
                authorName = authorName.slice(0, -this.QUOTE_NAME_SUFFIX.length).trim();
              }
              nameEle.remove();
              addToResult(authorName ? `[quote=${authorName}]` : '[quote]');
              this.parseHTMLUserContentInner($, childCheerio, reqUrl, content);
              addToResult('[/quote]');
              handled = true;
              break;
            }

            let hasBBCodeClass = false;
            const classNames = childCheerio.attr('class')?.split(' ') ?? [];
            for (const className of classNames) {
              const match = /^bbcode_(.+)$/.exec(className);
              const bbCode = match?.[1]?.toLowerCase();
              if (!bbCode) {
                continue;
              }
              hasBBCodeClass = true;

              if (this.BODYFUL_BBCODE_TAGS.has(bbCode)) {
                addToResult(`[${bbCode}]`);
                this.parseHTMLUserContentInner($, childCheerio, reqUrl, content);
                addToResult(`[/${bbCode}]`);
                handled = true;
                break;
              }
              if (this.BODYLESS_BBCODE_TAGS.has(bbCode)) {
                addToResult(`[${bbCode}]`);
                handled = true;
                break;
              }
            }

            if (!hasBBCodeClass) {
              this.parseHTMLUserContentInner($, childCheerio, reqUrl, content);
              handled = true;
              break;
            }

            break;
          }

          if (childCheerio.hasClass('parsed_nav_links')) {
            const prevLink = this.parseSubmissionAnchor(childCheerio.find('a:contains("PREV")')) ?? '-';
            const firstLink = this.parseSubmissionAnchor(childCheerio.find('a:contains("FIRST")')) ?? '-';
            const nextLink = this.parseSubmissionAnchor(childCheerio.find('a:contains("NEXT")')) ?? '-';

            if (prevLink !== '-') {
              content.refersToSubmissions.add(Number(prevLink));
            }

            if (firstLink !== '-') {
              content.refersToSubmissions.add(Number(firstLink));
            }

            if (nextLink !== '-') {
              content.refersToSubmissions.add(Number(nextLink));
            }

            addToResult(`[${prevLink},${firstLink},${nextLink}]`);

            handled = true;
            break;
          }

          if (childCheerio.hasClass('youtubeWrapper')) {
            const videoId = childCheerio.find('iframe').attr('src')?.split('/').pop()?.split('?', 1)[0];
            if (videoId) {
              addToResult(`[yt]${videoId}[/yt]`);
            }
            handled = true;
            break;
          }

          if (childCheerio.hasClass('smilie')) {
            // Ignore smilies, they are not useful as metadata anyway
            handled = true;
            break;
          }

          // If nothing BBCode-y is found, just treat it as content
          this.parseHTMLUserContentInner($, childCheerio, reqUrl, content);
          handled = true;
          break;
        case 'hr':
          content.text += '\n-----\n';
          handled = true;
          break;
      }

      if (handled) {
        continue;
      }

      logger.warn(`Unhandled element: ${childCheerio.toString()}`);
    }

    content.text = content.text.replace(this.STRIP_INVISIBLE_WHITESPACE_POST, '$1').trim();
  }
}
